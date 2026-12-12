package network

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// errNoPath means no direct link and no relay reaches a node.
var errNoPath = errors.New("no link or relay reaches the node")

// errListenerClosed ends the peer server when its runtime stops.
var errListenerClosed = errors.New("peer listener closed")

// peerConn is a stream that carries one peer request, with the node that
// sent it.
type peerConn struct {
	net.Conn
	peerID string
}

type peerContextKey struct{}

// peerConnContext puts the sending node into the request context of the
// peer server.
func peerConnContext(ctx context.Context, connection net.Conn) context.Context {
	if current, ok := connection.(*peerConn); ok {
		return context.WithValue(ctx, peerContextKey{}, current.peerID)
	}
	return ctx
}

func peerFromContext(ctx context.Context) string {
	peerID, _ := ctx.Value(peerContextKey{}).(string)
	return peerID
}

// streamListener hands request streams to the peer HTTP server.
type streamListener struct {
	connections chan net.Conn
	done        chan struct{}
	closeOnce   sync.Once
}

func newStreamListener() *streamListener {
	return &streamListener{connections: make(chan net.Conn), done: make(chan struct{})}
}

func (listener *streamListener) push(connection net.Conn) error {
	select {
	case listener.connections <- connection:
		return nil
	case <-listener.done:
		return errListenerClosed
	}
}

// Accept returns the next request stream.
func (listener *streamListener) Accept() (net.Conn, error) {
	select {
	case connection := <-listener.connections:
		return connection, nil
	case <-listener.done:
		return nil, errListenerClosed
	}
}

// Close stops Accept.
func (listener *streamListener) Close() error {
	listener.closeOnce.Do(func() { close(listener.done) })
	return nil
}

// Addr names the listener for net/http.
func (listener *streamListener) Addr() net.Addr { return streamAddress{} }

type streamAddress struct{}

func (streamAddress) Network() string { return "llm-router-peer" }
func (streamAddress) String() string  { return "peer" }

// handleStream serves one stream a neighbor opened.
func (rt *runtime) handleStream(neighbor string, stream net.Conn) {
	if err := stream.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		stream.Close()
		return
	}
	var open streamOpen
	if err := readFrame(stream, &open); err != nil {
		stream.Close()
		return
	}
	if err := stream.SetReadDeadline(time.Time{}); err != nil {
		stream.Close()
		return
	}
	switch open.Kind {
	case streamRelay:
		rt.relay(neighbor, open.Target, stream)
	case streamRelayed:
		if open.Target != rt.identity.NodeID || !open.Relayed {
			stream.Close()
			return
		}
		rt.serveRelayed(stream)
	default:
		if open.Target != rt.identity.NodeID || open.Relayed {
			stream.Close()
			return
		}
		rt.serveKind(open.Kind, neighbor, stream)
	}
}

// serveKind serves a stream whose sender is known: a neighbor on a direct
// stream, or the far end of an end-to-end TLS session on a relayed one.
func (rt *runtime) serveKind(kind, peerID string, stream net.Conn) {
	switch kind {
	case streamRequest:
		if err := rt.peerListener.push(&peerConn{Conn: stream, peerID: peerID}); err != nil {
			stream.Close()
		}
	case streamSync:
		defer stream.Close()
		if err := rt.answerSync(peerID, stream); err != nil {
			rt.service.logger.Debug("Membership sync fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
		}
	case streamCatalog:
		defer stream.Close()
		rt.answerCatalog(stream)
	case streamInviteClaim:
		defer stream.Close()
		rt.answerInviteClaim(peerID, stream)
	case streamDialBack:
		defer stream.Close()
		rt.answerDialBack(stream)
	default:
		stream.Close()
	}
}

// relay splices a stream from one neighbor to another. A relay accepts
// only streams that come straight from a neighbor and only towards a
// neighbor, so the longest path is origin, relay, target.
func (rt *runtime) relay(from, target string, inbound net.Conn) {
	defer inbound.Close()
	rt.mutex.RLock()
	outboundLink, ok := rt.links[target]
	rt.mutex.RUnlock()
	if !ok || target == from || target == rt.identity.NodeID {
		return
	}
	outbound, err := outboundLink.session.OpenStream()
	if err != nil {
		return
	}
	defer outbound.Close()
	if err := writeFrame(outbound, streamOpen{Kind: streamRelayed, Target: target, Relayed: true}); err != nil {
		return
	}
	rt.service.logger.Debug("Peer stream relays", "network_id", rt.id, "peer_node_id", from, "relay_node_id", rt.identity.NodeID, "node_id", target)
	splice(inbound, outbound)
}

// splice copies both ways until either side ends.
func splice(first, second net.Conn) {
	done := make(chan struct{}, 2)
	copyOne := func(destination, source net.Conn) {
		_, _ = io.Copy(destination, source)
		done <- struct{}{}
	}
	go copyOne(first, second)
	go copyOne(second, first)
	<-done
}

// serveRelayed runs the end-to-end TLS session of a relayed stream. The
// sender is the node whose key the session proves, never the relay.
func (rt *runtime) serveRelayed(stream net.Conn) {
	config, err := tlsConfig(rt.identity, rt.verifyMember)
	if err != nil {
		stream.Close()
		return
	}
	secure := tls.Server(stream, config)
	handshakeContext, cancel := context.WithTimeout(rt.ctx, handshakeTimeout)
	defer cancel()
	if err := secure.HandshakeContext(handshakeContext); err != nil {
		secure.Close()
		return
	}
	public, err := peerKey(secure.ConnectionState())
	if err != nil {
		secure.Close()
		return
	}
	if err := secure.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		secure.Close()
		return
	}
	var inner streamOpen
	if err := readFrame(secure, &inner); err != nil || inner.Target != rt.identity.NodeID || !inner.Relayed {
		secure.Close()
		return
	}
	if err := secure.SetReadDeadline(time.Time{}); err != nil {
		secure.Close()
		return
	}
	switch inner.Kind {
	case streamRelay, streamRelayed:
		secure.Close()
	default:
		rt.serveKind(inner.Kind, NodeIDFor(public), secure)
	}
}

// openStream opens a stream of one kind to a node: on the direct link when
// there is one, else through a relay with end-to-end TLS.
func (rt *runtime) openStream(ctx context.Context, target, kind string) (net.Conn, error) {
	if target == rt.identity.NodeID {
		return nil, errors.New("a node opens no stream to itself")
	}
	rt.mutex.RLock()
	direct, ok := rt.links[target]
	rt.mutex.RUnlock()
	if ok {
		stream, err := direct.session.OpenStream()
		if err != nil {
			return nil, fmt.Errorf("open stream: %w", err)
		}
		if err := writeFrame(stream, streamOpen{Kind: kind, Target: target}); err != nil {
			stream.Close()
			return nil, err
		}
		return stream, nil
	}
	relayLink, err := rt.pickRelay(target)
	if err != nil {
		return nil, err
	}
	stream, err := relayLink.session.OpenStream()
	if err != nil {
		return nil, fmt.Errorf("open relay stream: %w", err)
	}
	if err := writeFrame(stream, streamOpen{Kind: streamRelay, Target: target}); err != nil {
		stream.Close()
		return nil, err
	}
	config, err := tlsConfig(rt.identity, verifyNode(target))
	if err != nil {
		stream.Close()
		return nil, err
	}
	secure := tls.Client(stream, config)
	handshakeContext, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := secure.HandshakeContext(handshakeContext); err != nil {
		secure.Close()
		return nil, fmt.Errorf("relayed tls handshake: %w", err)
	}
	if err := writeFrame(secure, streamOpen{Kind: kind, Target: target, Relayed: true}); err != nil {
		secure.Close()
		return nil, err
	}
	return secure, nil
}

// pickRelay returns the neighbor with a live link to target and the lowest
// round-trip time.
func (rt *runtime) pickRelay(target string) (*link, error) {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	var best *link
	for neighbor, current := range rt.links {
		entry, ok := rt.states[neighbor]
		if !ok {
			continue
		}
		reaches := false
		for _, linked := range entry.state.Links {
			if linked == target {
				reaches = true
				break
			}
		}
		if !reaches {
			continue
		}
		if best == nil || current.roundTripDuration() < best.roundTripDuration() {
			best = current
		}
	}
	if best == nil {
		return nil, errNoPath
	}
	return best, nil
}

// routeOf describes how this node reaches another: "direct", "relayed"
// with the relay, or "offline".
func (rt *runtime) routeOf(target string) (string, string, time.Duration) {
	rt.mutex.RLock()
	direct, ok := rt.links[target]
	rt.mutex.RUnlock()
	if ok {
		return "direct", "", direct.roundTripDuration()
	}
	relayLink, err := rt.pickRelay(target)
	if err != nil {
		return "offline", "", 0
	}
	return "relayed", relayLink.peerID, relayLink.roundTripDuration()
}
