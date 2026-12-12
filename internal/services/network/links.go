package network

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

// LinkPath is the public-listener path peers dial.
const LinkPath = "/cluster/link"

// link is one live connection to a peer: TLS inside a WebSocket, yamux
// inside TLS. Either side opens streams on it.
type link struct {
	peerID    string
	dialedBy  string
	session   *yamux.Session
	roundTrip atomic.Int64
	closeOnce sync.Once
	done      chan struct{}
}

func (current *link) close() {
	current.closeOnce.Do(func() { current.session.Close() })
}

func (current *link) roundTripDuration() time.Duration {
	return time.Duration(current.roundTrip.Load())
}

func yamuxConfig() *yamux.Config {
	config := yamux.DefaultConfig()
	config.EnableKeepAlive = true
	config.KeepAliveInterval = pingInterval
	config.ConnectionWriteTimeout = offlineAfter
	config.LogOutput = io.Discard
	return config
}

// linkURL turns a public address into the WebSocket URL of its link path.
func linkURL(address, networkID string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return "", fmt.Errorf("parse address: %w", err)
	}
	switch parsed.Scheme {
	case "https":
		parsed.Scheme = "wss"
	case "http":
		parsed.Scheme = "ws"
	default:
		return "", fmt.Errorf("address %q must start with http:// or https://", address)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("address %q has no host", address)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + LinkPath
	parsed.RawQuery = url.Values{"network": {networkID}}.Encode()
	parsed.Fragment = ""
	return parsed.String(), nil
}

// NormalizeAddress validates a public address and returns its canonical
// form. An empty address stays empty: the node is outbound only.
func NormalizeAddress(address string) (string, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return "", nil
	}
	if _, err := linkURL(address, "check"); err != nil {
		return "", err
	}
	return strings.TrimRight(address, "/"), nil
}

// dialCarrier opens the WebSocket of a link and returns it as a byte
// stream that lives as long as lifetime.
func dialCarrier(ctx, lifetime context.Context, address, networkID string) (net.Conn, error) {
	target, err := linkURL(address, networkID)
	if err != nil {
		return nil, err
	}
	dialContext, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	connection, _, err := websocket.Dial(dialContext, target, &websocket.DialOptions{HTTPClient: &http.Client{}})
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}
	connection.SetReadLimit(maxFrameBytes)
	return websocket.NetConn(lifetime, connection, websocket.MessageBinary), nil
}

// clientHandshake runs TLS and the hello exchange on a dialed carrier.
func clientHandshake(ctx context.Context, carrier net.Conn, identity Identity, verify func(ed25519.PublicKey) error, request hello) (*tls.Conn, error) {
	config, err := tlsConfig(identity, verify)
	if err != nil {
		return nil, err
	}
	connection := tls.Client(carrier, config)
	handshakeContext, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := connection.HandshakeContext(handshakeContext); err != nil {
		return nil, fmt.Errorf("tls handshake: %w", err)
	}
	if err := connection.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return nil, err
	}
	if err := writeFrame(connection, request); err != nil {
		return nil, err
	}
	var reply helloReply
	if err := readFrame(connection, &reply); err != nil {
		return nil, err
	}
	if reply.Protocol != ProtocolVersion {
		return nil, &handshakeError{code: "network_protocol_mismatch", reason: fmt.Sprintf("peer speaks link protocol %d, this router %d", reply.Protocol, ProtocolVersion)}
	}
	if !reply.OK {
		return nil, &handshakeError{code: reply.Code, reason: reply.Reason}
	}
	if err := connection.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return connection, nil
}

// handshakeError is a refusal the peer stated.
type handshakeError struct {
	code   string
	reason string
}

func (e *handshakeError) Error() string {
	return fmt.Sprintf("peer refuses the link: %s", e.reason)
}

// HandleLink accepts a peer link on the public listener. The WebSocket
// carries TLS with the node key of the requested network; the hello then
// names the mode.
func (s *Service) HandleLink(w http.ResponseWriter, r *http.Request) {
	rt := s.runtime(r.URL.Query().Get("network"))
	if rt == nil || rt.isRemoved() {
		http.Error(w, "unknown network", http.StatusNotFound)
		return
	}
	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		s.logger.Debug("Peer link upgrade fails", "network_id", rt.id, "error", err)
		return
	}
	connection.SetReadLimit(maxFrameBytes)
	lifetime, cancel := context.WithCancel(rt.ctx)
	defer cancel()
	carrier := websocket.NetConn(lifetime, connection, websocket.MessageBinary)
	defer carrier.Close()
	config, err := tlsConfig(rt.identity, func(ed25519.PublicKey) error { return nil })
	if err != nil {
		s.logger.Warn("Peer link fails", "network_id", rt.id, "error", err)
		return
	}
	secure := tls.Server(carrier, config)
	handshakeContext, stopHandshake := context.WithTimeout(lifetime, handshakeTimeout)
	defer stopHandshake()
	if err := secure.HandshakeContext(handshakeContext); err != nil {
		s.logger.Debug("Peer link handshake fails", "network_id", rt.id, "error", err)
		return
	}
	public, err := peerKey(secure.ConnectionState())
	if err != nil {
		return
	}
	peerID := NodeIDFor(public)
	if err := secure.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return
	}
	var request hello
	if err := readFrame(secure, &request); err != nil {
		s.logger.Debug("Peer link hello fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
		return
	}
	refuse := func(code, reason string) {
		if err := writeFrame(secure, helloReply{Protocol: ProtocolVersion, Code: code, Reason: reason}); err != nil {
			s.logger.Debug("Peer link refusal fails", "network_id", rt.id, "error", err)
		}
	}
	if request.Protocol != ProtocolVersion {
		refuse("network_protocol_mismatch", fmt.Sprintf("this router speaks link protocol %d", ProtocolVersion))
		return
	}
	if request.NetworkID != rt.id {
		refuse("network_unknown", "this node is not in that network")
		return
	}
	switch request.Mode {
	case linkModeJoin:
		if err := writeFrame(secure, helloReply{Protocol: ProtocolVersion, OK: true}); err != nil {
			return
		}
		rt.serveJoin(lifetime, secure, public)
		return
	case linkModeProbe:
		if _, ok := rt.memberKey(peerID); !ok {
			refuse("network_not_member", "the peer is not a member")
			return
		}
		if err := writeFrame(secure, helloReply{Protocol: ProtocolVersion, OK: true}); err != nil {
			return
		}
		rt.recordInboundDialer(peerID)
		return
	case linkModeMember:
	default:
		refuse("network_bad_mode", "unknown link mode")
		return
	}
	if err := rt.verifyMember(public); err != nil {
		refuse("network_not_member", err.Error())
		return
	}
	if err := writeFrame(secure, helloReply{Protocol: ProtocolVersion, OK: true}); err != nil {
		return
	}
	if err := secure.SetDeadline(time.Time{}); err != nil {
		return
	}
	session, err := yamux.Server(secure, yamuxConfig())
	if err != nil {
		s.logger.Warn("Peer link fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
		return
	}
	rt.recordInboundDialer(peerID)
	current := &link{peerID: peerID, dialedBy: peerID, session: session, done: make(chan struct{})}
	rt.serveLink(current)
}

// recordInboundDialer notes a member that reached this node's address.
func (rt *runtime) recordInboundDialer(peerID string) {
	rt.mutex.Lock()
	rt.inboundDialers[peerID] = time.Now()
	rt.mutex.Unlock()
	rt.markOffersDirty()
}

// serveLink registers a link, serves its streams until it closes and then
// unregisters it. It blocks for the life of the link.
func (rt *runtime) serveLink(current *link) {
	if !rt.register(current) {
		current.close()
		return
	}
	rt.service.logger.Info("Peer link opens", "network_id", rt.id, "peer_node_id", current.peerID)
	rt.spawn(func() { rt.measureLink(current) })
	rt.spawn(func() {
		if err := rt.syncWith(rt.ctx, current.peerID); err != nil {
			rt.service.logger.Debug("Membership sync fails", "network_id", rt.id, "peer_node_id", current.peerID, "error", err)
		}
	})
	for {
		stream, err := current.session.AcceptStream()
		if err != nil {
			break
		}
		rt.spawn(func() { rt.handleStream(current.peerID, stream) })
	}
	close(current.done)
	rt.unregister(current)
	rt.service.logger.Info("Peer link closes", "network_id", rt.id, "peer_node_id", current.peerID)
}

// register adds a link. With two links to one peer both sides keep the one
// the lower node id dialed, so they agree without talking; a newer link dialed
// by the lower node replaces an older one from it.
func (rt *runtime) register(current *link) bool {
	rt.mutex.Lock()
	existing, ok := rt.links[current.peerID]
	lower := min(rt.identity.NodeID, current.peerID)
	if ok && existing.dialedBy == lower && current.dialedBy != lower {
		rt.mutex.Unlock()
		return false
	}
	rt.links[current.peerID] = current
	delete(rt.problems, current.peerID)
	delete(rt.dialDelay, current.peerID)
	delete(rt.nextDial, current.peerID)
	rt.mutex.Unlock()
	if ok {
		existing.close()
	}
	rt.markOffersDirty()
	return true
}

func (rt *runtime) unregister(current *link) {
	rt.mutex.Lock()
	if rt.links[current.peerID] == current {
		delete(rt.links, current.peerID)
	}
	rt.mutex.Unlock()
	rt.markOffersDirty()
}

// measureLink pings a link until it closes.
func (rt *runtime) measureLink(current *link) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		if duration, err := current.session.Ping(); err == nil {
			current.roundTrip.Store(int64(duration))
		}
		select {
		case <-current.done:
			return
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// dialLoop keeps links to members that have an address. A node without an
// address of its own keeps at most maxOutboundLinks links.
func (rt *runtime) dialLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		rt.dialDue()
		select {
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		case <-rt.dialNow:
		}
	}
}

func (rt *runtime) dialDue() {
	if rt.isRemoved() {
		return
	}
	type target struct {
		nodeID  string
		address string
	}
	rt.mutex.Lock()
	targets := []target{}
	for nodeID, member := range rt.members {
		if nodeID == rt.identity.NodeID || member.Removed || rt.dialing[nodeID] {
			continue
		}
		if _, linked := rt.links[nodeID]; linked {
			continue
		}
		entry, ok := rt.states[nodeID]
		if !ok || entry.state.Address == "" {
			continue
		}
		if time.Now().Before(rt.nextDial[nodeID]) {
			continue
		}
		targets = append(targets, target{nodeID: nodeID, address: entry.state.Address})
	}
	budget := len(targets)
	if rt.address == "" {
		budget = max(0, maxOutboundLinks-len(rt.links)-len(rt.dialing))
	}
	rand.Shuffle(len(targets), func(i, j int) { targets[i], targets[j] = targets[j], targets[i] })
	if len(targets) > budget {
		targets = targets[:budget]
	}
	for _, chosen := range targets {
		rt.dialing[chosen.nodeID] = true
	}
	rt.mutex.Unlock()
	for _, chosen := range targets {
		rt.spawn(func() { rt.dialMember(chosen.nodeID, chosen.address) })
	}
}

// dialMember opens and serves one outbound link.
func (rt *runtime) dialMember(nodeID, address string) {
	defer func() {
		rt.mutex.Lock()
		delete(rt.dialing, nodeID)
		rt.mutex.Unlock()
	}()
	carrier, err := dialCarrier(rt.ctx, rt.ctx, address, rt.id)
	if err == nil {
		var secure *tls.Conn
		secure, err = clientHandshake(rt.ctx, carrier, rt.identity, verifyNode(nodeID), hello{Protocol: ProtocolVersion, NetworkID: rt.id, RouterVersion: rt.service.routerVersion, Mode: linkModeMember})
		if err == nil {
			session, sessionErr := yamux.Client(secure, yamuxConfig())
			if sessionErr == nil {
				rt.serveLink(&link{peerID: nodeID, dialedBy: rt.identity.NodeID, session: session, done: make(chan struct{})})
				return
			}
			err = sessionErr
		}
		carrier.Close()
	}
	rt.mutex.Lock()
	delay := rt.dialDelay[nodeID]
	delay = min(max(redialMinimum, delay*2), redialMaximum)
	rt.dialDelay[nodeID] = delay
	jitter := time.Duration(rand.Int64N(int64(delay)/2 + 1))
	rt.nextDial[nodeID] = time.Now().Add(delay + jitter)
	var refusal *handshakeError
	if errors.As(err, &refusal) && refusal.code == "network_protocol_mismatch" {
		rt.problems[nodeID] = "protocol_mismatch"
	} else {
		delete(rt.problems, nodeID)
	}
	rt.mutex.Unlock()
	rt.service.logger.Debug("Peer link fails", "network_id", rt.id, "peer_node_id", nodeID, "error", err)
}

// linkedPeers returns the peers with a live link, sorted.
func (rt *runtime) linkedPeers() []string {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := make([]string, 0, len(rt.links))
	for nodeID := range rt.links {
		output = append(output, nodeID)
	}
	sort.Strings(output)
	return output
}
