// Command agent runs inside a throwaway debug-matrix container. It accepts an
// authenticated yamux session from the host, serves control RPCs (/health,
// /files, /exec) on host-opened streams, and forwards container traffic on
// 127.0.0.1:<proxy-port> back to the host wire-capture proxy on agent-opened
// streams.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

const (
	defaultControlPort = 18080
	defaultProxyPort   = 18081
	maxOutputBytes     = 8 << 20
	maxFileBytes       = 16 << 20
	sessionWaitTimeout = 10 * time.Second
)

type execRequest struct {
	Arguments []string `json:"arguments"`
	Directory string   `json:"directory"`
	Env       []string `json:"env"`
	Stdin     string   `json:"stdin"`
	TimeoutMS int64    `json:"timeout_ms"`
}

type execResponse struct {
	ExitCode        int    `json:"exit_code"`
	TimedOut        bool   `json:"timed_out"`
	DurationMS      int64  `json:"duration_ms"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
	Error           string `json:"error,omitempty"`
}

type fileListEntry struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	IsDir bool   `json:"is_dir"`
}

type limitedBuffer struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := len(data)
	remaining := b.limit - b.buffer.Len()
	if remaining <= 0 {
		b.truncated = true
		return total, nil
	}
	if len(data) > remaining {
		b.buffer.Write(data[:remaining])
		b.truncated = true
		return total, nil
	}
	b.buffer.Write(data)
	return total, nil
}

func (b *limitedBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String(), b.truncated
}

type agentServer struct {
	secret string

	sessionMu sync.Mutex
	session   *yamux.Session
	ready     chan struct{}
}

func newAgentServer(secret string) *agentServer {
	return &agentServer{
		secret: secret,
		ready:  make(chan struct{}),
	}
}

func (s *agentServer) setSession(session *yamux.Session) {
	s.sessionMu.Lock()
	old := s.session
	s.session = session
	close(s.ready)
	s.ready = make(chan struct{})
	s.sessionMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

func (s *agentServer) clearSession(session *yamux.Session) {
	s.sessionMu.Lock()
	if s.session == session {
		s.session = nil
	}
	s.sessionMu.Unlock()
}

func (s *agentServer) openStream(ctx context.Context) (net.Conn, error) {
	deadline := time.NewTimer(sessionWaitTimeout)
	defer deadline.Stop()
	for {
		s.sessionMu.Lock()
		session := s.session
		ready := s.ready
		s.sessionMu.Unlock()
		if session != nil && !session.IsClosed() {
			stream, err := session.Open()
			if err == nil {
				return stream, nil
			}
			// Fall through to wait if the session closed between the check and Open.
			if !session.IsClosed() {
				return nil, err
			}
		}
		select {
		case <-ready:
		case <-deadline.C:
			return nil, errors.New("no active host tunnel session")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *agentServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("PUT /files", s.handlePutFile)
	mux.HandleFunc("GET /files", s.handleGetFile)
	mux.HandleFunc("GET /files/list", s.handleListFiles)
	mux.HandleFunc("POST /exec", s.handleExec)
	return mux
}

func (s *agentServer) handleHealth(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":   true,
		"os":   runtime.GOOS,
		"arch": runtime.GOARCH,
	})
}

func (s *agentServer) handlePutFile(writer http.ResponseWriter, request *http.Request) {
	targetPath := strings.TrimSpace(request.URL.Query().Get("path"))
	if targetPath == "" || !filepath.IsAbs(targetPath) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "path must be absolute"})
		return
	}
	mode := fs.FileMode(0o644)
	if rawMode := strings.TrimSpace(request.URL.Query().Get("mode")); rawMode != "" {
		parsed, err := strconv.ParseUint(rawMode, 8, 32)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid mode"})
			return
		}
		mode = fs.FileMode(parsed)
	}
	data, err := io.ReadAll(io.LimitReader(request.Body, maxFileBytes+1))
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(data) > maxFileBytes {
		writeJSON(writer, http.StatusRequestEntityTooLarge, map[string]string{"error": "file exceeds size limit"})
		return
	}
	cleaned := filepath.Clean(targetPath)
	if err := os.MkdirAll(filepath.Dir(cleaned), 0o755); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := os.WriteFile(cleaned, data, mode); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "bytes": len(data)})
}

func (s *agentServer) handleGetFile(writer http.ResponseWriter, request *http.Request) {
	targetPath := strings.TrimSpace(request.URL.Query().Get("path"))
	if targetPath == "" || !filepath.IsAbs(targetPath) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "path must be absolute"})
		return
	}
	data, err := os.ReadFile(filepath.Clean(targetPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(writer, http.StatusNotFound, map[string]string{"error": "file not found"})
			return
		}
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writer.Header().Set("Content-Type", "application/octet-stream")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
}

func (s *agentServer) handleListFiles(writer http.ResponseWriter, request *http.Request) {
	root := strings.TrimSpace(request.URL.Query().Get("dir"))
	if root == "" || !filepath.IsAbs(root) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "dir must be absolute"})
		return
	}
	cleaned := filepath.Clean(root)
	entries := []fileListEntry{}
	err := filepath.WalkDir(cleaned, func(path string, entry fs.DirEntry, walkError error) error {
		if walkError != nil {
			return walkError
		}
		if path == cleaned {
			return nil
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(cleaned, path)
		if err != nil {
			return err
		}
		var size int64
		if !entry.IsDir() {
			if info, err := entry.Info(); err == nil {
				size = info.Size()
			}
		}
		entries = append(entries, fileListEntry{
			Path:  filepath.ToSlash(rel),
			Size:  size,
			IsDir: entry.IsDir(),
		})
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(writer, http.StatusNotFound, map[string]string{"error": "directory not found"})
			return
		}
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	writeJSON(writer, http.StatusOK, entries)
}

func (s *agentServer) handleExec(writer http.ResponseWriter, request *http.Request) {
	var body execRequest
	if err := json.NewDecoder(io.LimitReader(request.Body, 4<<20)).Decode(&body); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(body.Arguments) == 0 {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "arguments cannot be empty"})
		return
	}
	timeout := 4 * time.Minute
	if body.TimeoutMS > 0 {
		timeout = time.Duration(body.TimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()

	started := time.Now()
	command := exec.Command(body.Arguments[0], body.Arguments[1:]...)
	if body.Directory != "" {
		command.Dir = body.Directory
	}
	if len(body.Env) > 0 {
		command.Env = body.Env
	}
	if body.Stdin != "" {
		command.Stdin = strings.NewReader(body.Stdin)
	}
	stdout := &limitedBuffer{limit: maxOutputBytes}
	stderr := &limitedBuffer{limit: maxOutputBytes}
	command.Stdout = stdout
	command.Stderr = stderr
	configureProcessGroup(command)

	result := execResponse{}
	if err := command.Start(); err != nil {
		result.ExitCode = -1
		result.DurationMS = time.Since(started).Milliseconds()
		result.Error = err.Error()
		writeJSON(writer, http.StatusOK, result)
		return
	}

	done := make(chan error, 1)
	go func() { done <- command.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		result.TimedOut = true
		killProcessGroup(command)
		select {
		case waitErr = <-done:
		case <-time.After(3 * time.Second):
		}
	}

	result.DurationMS = time.Since(started).Milliseconds()
	result.Stdout, result.StdoutTruncated = stdout.snapshot()
	result.Stderr, result.StderrTruncated = stderr.snapshot()

	if result.TimedOut {
		result.ExitCode = -1
		result.Error = fmt.Sprintf("command timed out after %s", timeout)
	} else if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
		} else {
			result.ExitCode = -1
			result.Error = waitErr.Error()
		}
	}
	writeJSON(writer, http.StatusOK, result)
}

func (s *agentServer) authenticateConnection(conn net.Conn) (*bufio.Reader, bool) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, false
	}
	line = strings.TrimRight(line, "\r\n")
	token, ok := strings.CutPrefix(line, "AUTH ")
	if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(s.secret)) != 1 {
		_, _ = io.WriteString(conn, "ERR unauthorized\n")
		return nil, false
	}
	if _, err := io.WriteString(conn, "OK\n"); err != nil {
		return nil, false
	}
	_ = conn.SetDeadline(time.Time{})
	return reader, true
}

func (s *agentServer) serveYamux(ctx context.Context, conn io.ReadWriteCloser) error {
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	config.KeepAliveInterval = 15 * time.Second
	config.ConnectionWriteTimeout = 15 * time.Second
	session, err := yamux.Server(conn, config)
	if err != nil {
		return err
	}
	s.setSession(session)
	defer func() {
		s.clearSession(session)
		_ = session.Close()
	}()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()

	server := &http.Server{Handler: s.handler()}
	err = server.Serve(session)
	if errors.Is(err, net.ErrClosed) || errors.Is(err, yamux.ErrSessionShutdown) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *agentServer) serveLocalProxy(ctx context.Context, listener net.Listener) {
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		client, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.forwardProxyConn(ctx, client)
	}
}

func (s *agentServer) forwardProxyConn(ctx context.Context, client net.Conn) {
	defer client.Close()
	upstream, err := s.openStream(ctx)
	if err != nil {
		return
	}
	defer upstream.Close()
	pipe(client, upstream)
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(data []byte) (int, error) {
	return c.reader.Read(data)
}

type stdioConn struct {
	reader *bufio.Reader
	writer io.Writer
}

func (c *stdioConn) Read(data []byte) (int, error)  { return c.reader.Read(data) }
func (c *stdioConn) Write(data []byte) (int, error) { return c.writer.Write(data) }
func (c *stdioConn) Close() error                   { return nil }

func pipe(left, right net.Conn) {
	var group sync.WaitGroup
	group.Add(2)
	copyHalf := func(dst, src net.Conn) {
		defer group.Done()
		_, _ = io.Copy(dst, src)
		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
	}
	go copyHalf(left, right)
	go copyHalf(right, left)
	group.Wait()
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func runServe(ctx context.Context, controlPort, proxyPort int, secret string) error {
	agent := newAgentServer(secret)
	proxyListener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort))
	if err != nil {
		return fmt.Errorf("listen proxy port %d: %w", proxyPort, err)
	}
	defer proxyListener.Close()
	go agent.serveLocalProxy(ctx, proxyListener)

	controlListener, err := net.Listen("tcp", fmt.Sprintf(":%d", controlPort))
	if err != nil {
		return fmt.Errorf("listen control port %d: %w", controlPort, err)
	}
	defer controlListener.Close()
	go func() {
		<-ctx.Done()
		_ = controlListener.Close()
	}()

	for {
		conn, err := controlListener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func(raw net.Conn) {
			reader, ok := agent.authenticateConnection(raw)
			if !ok {
				_ = raw.Close()
				return
			}
			_ = agent.serveYamux(ctx, &bufferedConn{Conn: raw, reader: reader})
		}(conn)
	}
}

func runStdio(ctx context.Context, proxyPort int, secret string) error {
	agent := newAgentServer(secret)
	proxyListener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort))
	if err != nil {
		return fmt.Errorf("listen proxy port %d: %w", proxyPort, err)
	}
	defer proxyListener.Close()
	go agent.serveLocalProxy(ctx, proxyListener)

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return err
	}
	line = strings.TrimRight(line, "\r\n")
	token, ok := strings.CutPrefix(line, "AUTH ")
	if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
		_, _ = io.WriteString(os.Stdout, "ERR unauthorized\n")
		return errors.New("unauthorized")
	}
	if _, err := io.WriteString(os.Stdout, "OK\n"); err != nil {
		return err
	}
	return agent.serveYamux(ctx, &stdioConn{reader: reader, writer: os.Stdout})
}

func main() {
	mode := "serve"
	arguments := os.Args[1:]
	if len(arguments) > 0 && !strings.HasPrefix(arguments[0], "-") {
		mode = arguments[0]
		arguments = arguments[1:]
	}
	flags := flag.NewFlagSet("matrix-agent", flag.ExitOnError)
	controlPort := flags.Int("port", defaultControlPort, "control TCP port")
	proxyPort := flags.Int("proxy-port", defaultProxyPort, "local reverse proxy port")
	if err := flags.Parse(arguments); err != nil {
		os.Exit(2)
	}
	secret := strings.TrimSpace(os.Getenv("MATRIX_AGENT_SECRET"))
	if secret == "" {
		fmt.Fprintln(os.Stderr, "MATRIX_AGENT_SECRET is required")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch mode {
	case "serve":
		err = runServe(ctx, *controlPort, *proxyPort, secret)
	case "stdio":
		err = runStdio(ctx, *proxyPort, secret)
	default:
		err = fmt.Errorf("unknown mode %q (want serve or stdio)", mode)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
