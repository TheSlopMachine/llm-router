package dockergateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// ErrUplinkUnavailable reports that no router uplink is currently connected.
var ErrUplinkUnavailable = errors.New("gateway uplink is not connected")

// RunUplink connects to socketPath inside the gateway container and bridges
// stdin/stdout to it for the router's ExecAttach session.
func RunUplink(ctx context.Context, socketPath string, input io.Reader, output io.Writer) error {
	if socketPath == "" {
		socketPath = DefaultUplinkSocket
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return fmt.Errorf("dial uplink socket %s: %w", socketPath, err)
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	go func() {
		_, _ = io.Copy(conn, input)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, err = io.Copy(output, conn)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// UplinkServer accepts persistent yamux sessions from the router over a local
// Unix socket, receives live route policies, emits egress_blocked events, and
// serves incoming relay streams.
type UplinkServer struct {
	proxy *Proxy

	mu          sync.Mutex
	session     *yamux.Session
	controlSend io.Writer
	controlMu   sync.Mutex
	readyCh     chan struct{}

	policyMu     sync.RWMutex
	routes       map[string]string
	defaultRoute string
}

// NewUplinkServer builds an UplinkServer bound to proxy.
func NewUplinkServer(proxy *Proxy) *UplinkServer {
	return &UplinkServer{
		proxy:   proxy,
		readyCh: make(chan struct{}),
		routes:  make(map[string]string),
	}
}

// Serve listens on socketPath until ctx ends.
func (u *UplinkServer) Serve(ctx context.Context, socketPath string) error {
	if socketPath == "" {
		socketPath = DefaultUplinkSocket
	}
	if dir := filepath.Dir(socketPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create uplink socket dir %s: %w", dir, err)
		}
	}
	_ = os.Remove(socketPath)
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen uplink %s: %w", socketPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(socketPath)
	}()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go u.handleUplinkConn(ctx, conn)
	}
}

func (u *UplinkServer) handleUplinkConn(ctx context.Context, conn net.Conn) {
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.ConnectionWriteTimeout = 10 * time.Second

	sess, err := yamux.Server(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return
	}

	u.mu.Lock()
	old := u.session
	u.session = sess
	close(u.readyCh)
	u.readyCh = make(chan struct{})
	u.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	defer func() {
		u.mu.Lock()
		if u.session == sess {
			u.session = nil
			u.controlMu.Lock()
			u.controlSend = nil
			u.controlMu.Unlock()
		}
		u.mu.Unlock()
		_ = sess.Close()
	}()

	for {
		stream, err := sess.Accept()
		if err != nil {
			return
		}
		go u.handleIncomingStream(ctx, stream)
	}
}

func (u *UplinkServer) handleIncomingStream(ctx context.Context, stream net.Conn) {
	reader := bufio.NewReader(stream)
	var hdr StreamHeader
	if err := ReadFrame(reader, &hdr); err != nil {
		_ = stream.Close()
		return
	}
	switch hdr.Kind {
	case StreamKindControl:
		u.handleControlStream(ctx, stream, reader)
	case StreamKindRelay:
		u.handleRelayStream(ctx, stream, reader, hdr.Target)
	default:
		_ = stream.Close()
	}
}

func (u *UplinkServer) handleControlStream(_ context.Context, stream net.Conn, reader *bufio.Reader) {
	defer stream.Close()
	u.controlMu.Lock()
	u.controlSend = stream
	u.controlMu.Unlock()

	for {
		var msg ControlMessage
		if err := ReadFrame(reader, &msg); err != nil {
			return
		}
		if msg.Type == ControlTypePolicy {
			u.policyMu.Lock()
			u.routes = make(map[string]string, len(msg.Routes))
			for k, v := range msg.Routes {
				u.routes[k] = v
			}
			if msg.DefaultRoute != "" {
				u.defaultRoute = msg.DefaultRoute
			}
			u.policyMu.Unlock()
		}
	}
}

func (u *UplinkServer) handleRelayStream(ctx context.Context, stream net.Conn, reader *bufio.Reader, target string) {
	defer stream.Close()
	dialer := net.Dialer{Timeout: dialTimeout}
	upstream, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		_ = WriteFrame(stream, DialReply{OK: false, Error: err.Error()})
		return
	}
	defer upstream.Close()
	if err := WriteFrame(stream, DialReply{OK: true}); err != nil {
		return
	}
	if buffered := reader.Buffered(); buffered > 0 {
		pending := make([]byte, buffered)
		if _, err := io.ReadFull(reader, pending); err != nil {
			return
		}
		if _, err := upstream.Write(pending); err != nil {
			return
		}
	}
	Pipe(stream, upstream)
}

// WaitSession returns the active yamux session, waiting up to maxWait for a
// reconnect before failing closed.
func (u *UplinkServer) WaitSession(ctx context.Context, maxWait time.Duration) (*yamux.Session, error) {
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	for {
		u.mu.Lock()
		sess := u.session
		ch := u.readyCh
		u.mu.Unlock()
		if sess != nil && !sess.IsClosed() {
			return sess, nil
		}
		select {
		case <-ch:
		case <-deadline.C:
			return nil, ErrUplinkUnavailable
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// RouteMode returns the route mode ("direct" or "proxy") for routeKey, or
// false if unknown.
func (u *UplinkServer) RouteMode(routeKey string) (string, bool) {
	u.policyMu.RLock()
	defer u.policyMu.RUnlock()
	if routeKey != "" {
		if mode, ok := u.routes[routeKey]; ok {
			return mode, true
		}
	}
	if u.defaultRoute != "" {
		if mode, ok := u.routes[u.defaultRoute]; ok {
			return mode, true
		}
	}
	if len(u.routes) == 1 {
		for _, mode := range u.routes {
			return mode, true
		}
	}
	return "", false
}

// EmitEvent sends an egress_blocked event to the router over the active
// control stream, falling back to stdout if disconnected.
func (u *UplinkServer) EmitEvent(event Event) {
	u.controlMu.Lock()
	w := u.controlSend
	if w != nil {
		err := WriteFrame(w, ControlMessage{
			Type:   ControlTypeEgressBlocked,
			Host:   event.Host,
			Reason: event.Reason,
		})
		u.controlMu.Unlock()
		if err == nil {
			return
		}
	} else {
		u.controlMu.Unlock()
	}
	if u.proxy != nil {
		u.proxy.emit(event)
	}
}
