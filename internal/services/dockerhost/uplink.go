package dockerhost

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/hashicorp/yamux"
)

// ProxyRouter dials outbound targets for gateway proxy-mode streams.
type ProxyRouter interface {
	DialRoute(ctx context.Context, providerID string, allowList netguard.HostAllowList, targetAddr string) (net.Conn, string, error)
}

// RoutePolicyProvider supplies per-provider route modes ("direct" or "proxy")
// for a plugin's gateway.
type RoutePolicyProvider interface {
	RouteModes(ctx context.Context, pluginID string) (routes map[string]string, defaultRoute string, err error)
}

// SetProxyRouter wires the outbound proxy router for Docker gateway uplinks.
func (service *Service) SetProxyRouter(router ProxyRouter) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.proxyRouter = router
}

// SetRoutePolicyProvider wires the live route policy lookup for gateways.
func (service *Service) SetRoutePolicyProvider(provider RoutePolicyProvider) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.routePolicy = provider
}

type gatewayUplink struct {
	pluginID    string
	gatewayName string
	allowList   netguard.HostAllowList
	allowHosts  []string

	cancel context.CancelFunc

	mu      sync.Mutex
	session *yamux.Session
	control io.Writer
	// pushMu serializes policy pushes from route lookup to write: without
	// it a push that read older routes could land after a newer one and
	// leave the gateway on the old policy.
	pushMu sync.Mutex
}

type uplinkManager struct {
	service *Service

	mu      sync.Mutex
	entries map[string]*gatewayUplink
}

func newUplinkManager(service *Service) *uplinkManager {
	return &uplinkManager{
		service: service,
		entries: make(map[string]*gatewayUplink),
	}
}

// ensure starts the uplink supervisor for policy.PluginID if not already
// running. A caller can still hold a session that resetSession replaced:
// stopAll clears the live session under m.mu, so the check here never
// starts a supervisor on a closed client.
func (m *uplinkManager) ensure(current *session, policy Policy) {
	if m == nil || current == nil {
		return
	}
	gwName := current.gatewayName(policy.PluginID)
	allowList := netguard.NewHostAllowList(policy.AllowHosts)

	m.mu.Lock()
	m.service.sessionMu.Lock()
	live := m.service.current == current
	m.service.sessionMu.Unlock()
	if !live {
		m.mu.Unlock()
		return
	}
	if existing, ok := m.entries[policy.PluginID]; ok {
		existing.mu.Lock()
		existing.allowList = allowList
		existing.allowHosts = append([]string(nil), policy.AllowHosts...)
		existing.mu.Unlock()
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	entry := &gatewayUplink{
		pluginID:    policy.PluginID,
		gatewayName: gwName,
		allowList:   allowList,
		allowHosts:  append([]string(nil), policy.AllowHosts...),
		cancel:      cancel,
	}
	m.entries[policy.PluginID] = entry
	m.mu.Unlock()

	go m.supervise(ctx, current, entry)
}

func (m *uplinkManager) stopPlugin(pluginID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	entry, ok := m.entries[pluginID]
	if ok {
		delete(m.entries, pluginID)
	}
	m.mu.Unlock()
	if ok {
		entry.cancel()
		entry.closeSession()
	}
}

// stopAll stops every uplink. detach, when set, runs under m.mu before the
// stop: ensure checks the live session under the same lock, so a session
// that detach clears never gets a new uplink.
func (m *uplinkManager) stopAll(detach func()) {
	if m == nil {
		if detach != nil {
			detach()
		}
		return
	}
	m.mu.Lock()
	if detach != nil {
		detach()
	}
	entries := m.entries
	m.entries = make(map[string]*gatewayUplink)
	m.mu.Unlock()
	for _, entry := range entries {
		entry.cancel()
		entry.closeSession()
	}
}

func (entry *gatewayUplink) closeSession() {
	entry.mu.Lock()
	sess := entry.session
	entry.session = nil
	entry.control = nil
	entry.mu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
}

func (m *uplinkManager) supervise(ctx context.Context, current *session, entry *gatewayUplink) {
	backoff := 250 * time.Millisecond
	const maxBackoff = 10 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := m.runSession(ctx, current, entry)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.service.logDebug("Docker gateway uplink disconnected", "plugin_id", entry.pluginID, "error", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (m *uplinkManager) runSession(ctx context.Context, current *session, entry *gatewayUplink) error {
	execSess, err := current.client.ExecAttach(ctx, entry.gatewayName, dockerengine.ExecConfig{
		Cmd: []string{gatewayBinaryPath, "uplink"},
	})
	if err != nil {
		return err
	}
	defer execSess.Close()

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.ConnectionWriteTimeout = 10 * time.Second

	sess, err := yamux.Client(execSess.Conn(), cfg)
	if err != nil {
		return err
	}
	defer sess.Close()
	// A stop can run before the session is stored on the entry, so
	// closeSession misses it. Closing on ctx ends Accept in every case.
	stopClose := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stopClose()

	ctrlStream, err := sess.Open()
	if err != nil {
		return err
	}
	if err := dockergateway.WriteFrame(ctrlStream, dockergateway.StreamHeader{Kind: dockergateway.StreamKindControl}); err != nil {
		_ = ctrlStream.Close()
		return err
	}

	entry.mu.Lock()
	entry.session = sess
	entry.control = ctrlStream
	entry.mu.Unlock()
	defer entry.closeSession()

	m.pushPolicy(ctx, entry)

	// Read real-time egress_blocked events from gateway.
	go func() {
		reader := bufio.NewReader(ctrlStream)
		for {
			var msg dockergateway.ControlMessage
			if err := dockergateway.ReadFrame(reader, &msg); err != nil {
				return
			}
			if msg.Type == dockergateway.ControlTypeEgressBlocked {
				m.service.logWarn("Docker egress blocked", "plugin_id", entry.pluginID, "code", "docker_egress_blocked", "host", msg.Host, "reason", msg.Reason)
			}
		}
	}()

	for {
		stream, err := sess.Accept()
		if err != nil {
			return err
		}
		go m.handleGatewayStream(ctx, entry, stream)
	}
}

func (m *uplinkManager) pushPolicy(ctx context.Context, entry *gatewayUplink) {
	entry.pushMu.Lock()
	defer entry.pushMu.Unlock()
	m.service.wiringMu.RLock()
	provider := m.service.routePolicy
	m.service.wiringMu.RUnlock()

	routes := map[string]string{}
	defaultRoute := ""
	if provider != nil {
		var err error
		routes, defaultRoute, err = provider.RouteModes(ctx, entry.pluginID)
		if err != nil {
			m.service.logDebug("Docker route policy lookup fails", "plugin_id", entry.pluginID, "error", err)
			return
		}
	}

	entry.mu.Lock()
	ctrl := entry.control
	allowHosts := append([]string(nil), entry.allowHosts...)
	entry.mu.Unlock()
	if ctrl == nil {
		return
	}
	_ = dockergateway.WriteFrame(ctrl, dockergateway.ControlMessage{
		Type:         dockergateway.ControlTypePolicy,
		AllowHosts:   allowHosts,
		Routes:       routes,
		DefaultRoute: defaultRoute,
	})
}

// NotifyPolicyChanged pushes updated route policies to active gateway uplinks.
// Empty pluginID notifies all active gateways.
func (service *Service) NotifyPolicyChanged(pluginID string) {
	if service == nil || service.uplink == nil {
		return
	}
	service.uplink.mu.Lock()
	var targets []*gatewayUplink
	for id, entry := range service.uplink.entries {
		if pluginID == "" || id == pluginID {
			targets = append(targets, entry)
		}
	}
	service.uplink.mu.Unlock()
	for _, entry := range targets {
		go func(target *gatewayUplink) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			service.uplink.pushPolicy(ctx, target)
		}(entry)
	}
}

func (m *uplinkManager) handleGatewayStream(ctx context.Context, entry *gatewayUplink, stream net.Conn) {
	defer stream.Close()
	reader := bufio.NewReader(stream)
	var hdr dockergateway.StreamHeader
	if err := dockergateway.ReadFrame(reader, &hdr); err != nil {
		return
	}
	if hdr.Kind != dockergateway.StreamKindTCP {
		_ = dockergateway.WriteFrame(stream, dockergateway.DialReply{OK: false, Error: "unsupported stream kind"})
		return
	}

	m.service.wiringMu.RLock()
	router := m.service.proxyRouter
	m.service.wiringMu.RUnlock()
	if router == nil {
		_ = dockergateway.WriteFrame(stream, dockergateway.DialReply{OK: false, Error: "proxy router is not wired"})
		return
	}

	entry.mu.Lock()
	allowList := entry.allowList
	entry.mu.Unlock()

	target := net.JoinHostPort(hdr.Host, itoa(hdr.Port))
	upstream, _, err := router.DialRoute(ctx, hdr.RouteKey, allowList, target)
	if err != nil {
		_ = dockergateway.WriteFrame(stream, dockergateway.DialReply{OK: false, Error: err.Error()})
		return
	}
	defer upstream.Close()

	if err := dockergateway.WriteFrame(stream, dockergateway.DialReply{OK: true}); err != nil {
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
	dockergateway.Pipe(stream, upstream)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// dialRelay opens a relay stream over the plugin's active yamux uplink.
func (m *uplinkManager) dialRelay(pluginID, address string) (net.Conn, error) {
	if m == nil {
		return nil, errors.New("uplink not initialized")
	}
	m.mu.Lock()
	entry := m.entries[pluginID]
	m.mu.Unlock()
	if entry == nil {
		return nil, dockergateway.ErrUplinkUnavailable
	}
	entry.mu.Lock()
	sess := entry.session
	entry.mu.Unlock()
	if sess == nil || sess.IsClosed() {
		return nil, dockergateway.ErrUplinkUnavailable
	}
	stream, err := sess.Open()
	if err != nil {
		return nil, err
	}
	if err := dockergateway.WriteFrame(stream, dockergateway.StreamHeader{
		Kind:   dockergateway.StreamKindRelay,
		Target: address,
	}); err != nil {
		_ = stream.Close()
		return nil, err
	}
	reader := bufio.NewReader(stream)
	var reply dockergateway.DialReply
	if err := dockergateway.ReadFrame(reader, &reply); err != nil {
		_ = stream.Close()
		return nil, err
	}
	if !reply.OK {
		_ = stream.Close()
		return nil, errors.New(reply.Error)
	}
	return stream, nil
}
