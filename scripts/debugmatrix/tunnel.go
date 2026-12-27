package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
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

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(data []byte) (int, error) {
	return c.reader.Read(data)
}

type agentClient struct {
	session *yamux.Session
	http    *http.Client
	done    chan struct{}
}

func connectAgentTCP(ctx context.Context, address, secret, proxyAddr string) (*agentClient, error) {
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		conn, err := dialAndHandshake(ctx, address, secret)
		if err == nil {
			return newAgentClient(conn, proxyAddr)
		}
		lastErr = err
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("connect matrix-agent at %s: %w", address, lastErr)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func dialAndHandshake(ctx context.Context, address, secret string) (io.ReadWriteCloser, error) {
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "AUTH "+secret+"\n"); err != nil {
		conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	if strings.TrimSpace(line) != "OK" {
		conn.Close()
		return nil, fmt.Errorf("agent handshake rejected: %s", strings.TrimSpace(line))
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, reader: reader}, nil
}

func newAgentClient(conn io.ReadWriteCloser, proxyAddr string) (*agentClient, error) {
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	config.KeepAliveInterval = 15 * time.Second
	config.ConnectionWriteTimeout = 15 * time.Second
	session, err := yamux.Client(conn, config)
	if err != nil {
		conn.Close()
		return nil, err
	}

	client := &agentClient{
		session: session,
		done:    make(chan struct{}),
		http: &http.Client{
			Transport: &http.Transport{
				DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
					return session.Open()
				},
				DisableKeepAlives: false,
			},
			// Individual exec calls bound themselves via request context and timeout_ms.
			Timeout: 0,
		},
	}

	go client.acceptProxyStreams(proxyAddr)
	return client, nil
}

func (c *agentClient) acceptProxyStreams(proxyAddr string) {
	defer close(c.done)
	for {
		stream, err := c.session.Accept()
		if err != nil {
			return
		}
		go func(inbound net.Conn) {
			defer inbound.Close()
			if proxyAddr == "" {
				return
			}
			outbound, err := net.DialTimeout("tcp", proxyAddr, 5*time.Second)
			if err != nil {
				return
			}
			defer outbound.Close()
			pipeConns(inbound, outbound)
		}(stream)
	}
}

func pipeConns(left, right net.Conn) {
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

func (c *agentClient) Close() error {
	if c == nil || c.session == nil {
		return nil
	}
	return c.session.Close()
}

func (c *agentClient) health(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/health", nil)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("agent health returned HTTP %d", response.StatusCode)
	}
	return nil
}

func (c *agentClient) putFile(ctx context.Context, path string, data []byte, mode int) error {
	query := url.Values{}
	query.Set("path", path)
	if mode > 0 {
		query.Set("mode", strconv.FormatInt(int64(mode), 8))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://agent/files?"+query.Encode(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("put file %s: http %d: %s", path, response.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *agentClient) getFile(ctx context.Context, path string) ([]byte, bool, error) {
	query := url.Values{}
	query.Set("path", path)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/files?"+query.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, false, fmt.Errorf("get file %s: http %d: %s", path, response.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func (c *agentClient) listFiles(ctx context.Context, dir string) ([]fileListEntry, error) {
	query := url.Values{}
	query.Set("dir", dir)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/files/list?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, fmt.Errorf("list files %s: http %d: %s", dir, response.StatusCode, strings.TrimSpace(string(body)))
	}
	var entries []fileListEntry
	if err := json.NewDecoder(response.Body).Decode(&entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func (c *agentClient) exec(ctx context.Context, req execRequest) (execResponse, error) {
	encoded, err := json.Marshal(req)
	if err != nil {
		return execResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent/exec", bytes.NewReader(encoded))
	if err != nil {
		return execResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return execResponse{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return execResponse{}, fmt.Errorf("agent exec: http %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	var result execResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return execResponse{}, err
	}
	return result, nil
}
