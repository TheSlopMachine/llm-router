// Package requestsource identifies which listener served a request.
// The public listener requires bootstrapping and authentication; the
// loopback-only admin listener answers without either. The edge middleware
// stores the source in the request context; business logic branches on it
// where behavior differs. A missing value reads as public, so unknown
// callers face authentication, never a bypass.
package requestsource

import (
	"context"
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// RequestSource is the listener that served a request.
type RequestSource int

const (
	// RequestSourcePublic requires bootstrapping and authentication.
	RequestSourcePublic RequestSource = iota
	// RequestSourcePrivate answers without authentication or
	// bootstrapping. It binds loopback only; the bind is the protection.
	RequestSourcePrivate
	// RequestSourcePeer is a request a member of a router network sent over
	// an authenticated link. It runs under the network grant the peer
	// middleware resolved, never unrestricted.
	RequestSourcePeer
)

// contextKey carries the RequestSource. Unexported: callers use
// ContextWithSource and SourceFromContext only.
type contextKey struct{}

// peerGrantKey carries the grant of a peer request.
type peerGrantKey struct{}

// ContextWithSource returns ctx carrying source. The peer source is set only
// through ContextWithPeerGrant, which also carries its grant.
func ContextWithSource(ctx context.Context, source RequestSource) context.Context {
	if source == RequestSourcePeer {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, source)
}

// networkExecutionKey marks a request that runs for a router network.
type networkExecutionKey struct{}

// ContextWithPeerGrant marks ctx as a peer request running under grant. A
// nil grant leaves ctx unmarked, so the request faces public authentication.
// A peer request always runs for a network, so the mark comes with it.
func ContextWithPeerGrant(ctx context.Context, grant *models.Grant) context.Context {
	if grant == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, contextKey{}, RequestSourcePeer)
	ctx = context.WithValue(ctx, peerGrantKey{}, grant)
	return context.WithValue(ctx, networkExecutionKey{}, true)
}

// RunsForNetwork reports whether ctx runs a request for a router network.
// The router refuses network providers under this mark: only the node that
// received the client request routes into a network.
func RunsForNetwork(ctx context.Context) bool {
	marked, _ := ctx.Value(networkExecutionKey{}).(bool)
	return marked
}

// PeerGrantFromContext returns the grant of a peer request, or nil.
func PeerGrantFromContext(ctx context.Context) *models.Grant {
	if SourceFromContext(ctx) != RequestSourcePeer {
		return nil
	}
	grant, _ := ctx.Value(peerGrantKey{}).(*models.Grant)
	return grant
}

// SourceFromContext returns the RequestSource in ctx, defaulting to
// RequestSourcePublic when absent so unknown callers face authentication.
// Only an exact private or peer value reads as such.
func SourceFromContext(ctx context.Context) RequestSource {
	source, ok := ctx.Value(contextKey{}).(RequestSource)
	if ok && (source == RequestSourcePrivate || source == RequestSourcePeer) {
		return source
	}
	return RequestSourcePublic
}

// Middleware stores source in every request context reaching next.
func Middleware(source RequestSource) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(ContextWithSource(r.Context(), source)))
		})
	}
}
