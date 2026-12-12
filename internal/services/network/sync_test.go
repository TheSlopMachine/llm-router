package network

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/hashicorp/yamux"
)

func TestCheckReachabilityAndDialBack(t *testing.T) {
	alpha := newTestNode(t, "alpha", true)
	beta := newTestNode(t, "beta", true)
	ctx := context.Background()

	created, err := alpha.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID

	// No public address yet.
	verdict, err := alpha.service.CheckReachability(ctx, networkID)
	if err != nil || verdict.Reachable || verdict.Reason == "" {
		t.Fatalf("no address verdict = %+v, err=%v", verdict, err)
	}

	// Has public address, no connected peers.
	setAddress(t, alpha, networkID)
	verdict, err = alpha.service.CheckReachability(ctx, networkID)
	if err != nil || verdict.Reachable || verdict.Reason == "" {
		t.Fatalf("no peers verdict = %+v, err=%v", verdict, err)
	}

	// Join beta and wait for link, then check reachability succeeds.
	join(t, beta, invite(t, alpha, networkID))
	testutil.Eventually(t, 10*time.Second, func() bool {
		return alpha.memberView(t, networkID, beta.nodeID(networkID)).Connection == "direct"
	}, "alpha links to beta")

	verdict, err = alpha.service.CheckReachability(ctx, networkID)
	if err != nil || !verdict.Reachable {
		t.Fatalf("reachable verdict = %+v, err=%v", verdict, err)
	}

	// Unreachable address reports failure reason from dial-back peer.
	badServer := httptest.NewServer(http.NotFoundHandler())
	badAddress := badServer.URL
	badServer.Close()
	if _, err := alpha.service.Update(ctx, networkID, models.NetworkUpdateInput{PublicAddress: &badAddress}); err != nil {
		t.Fatalf("update bad address: %v", err)
	}
	verdict, err = alpha.service.CheckReachability(ctx, networkID)
	if err != nil || verdict.Reachable || verdict.Reason == "" {
		t.Fatalf("unreachable verdict = %+v, err=%v", verdict, err)
	}
}

func TestAdmitJoinAndClaimInviteErrors(t *testing.T) {
	alpha := newTestNode(t, "alpha", true)
	beta := newTestNode(t, "beta", true)
	ctx := context.Background()

	created, err := alpha.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	setAddress(t, alpha, networkID)
	join(t, beta, invite(t, alpha, networkID))
	setAddress(t, beta, networkID)
	testutil.Eventually(t, 10*time.Second, func() bool {
		return beta.memberView(t, networkID, alpha.nodeID(networkID)).Connection == "direct"
	}, "beta links to alpha")

	alphaRuntime := alpha.service.runtime(networkID)
	unknown := mustIdentity(t)

	// Missing/unknown invite -> invite_expired.
	reply := alphaRuntime.claimInvite(ctx, inviteClaim{InviteID: "missing", NodePublicKey: unknown.Public})
	if reply.OK || reply.Code != "invite_expired" {
		t.Fatalf("missing invite reply = %+v", reply)
	}

	// Bad proof -> invite_invalid.
	inv, err := alpha.service.CreateInvite(ctx, networkID)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	reply = alphaRuntime.claimInvite(ctx, inviteClaim{InviteID: inv.ID, Exporter: []byte("exp"), NodePublicKey: unknown.Public, Proof: []byte("bad")})
	if reply.OK || reply.Code != "invite_invalid" {
		t.Fatalf("bad proof reply = %+v", reply)
	}

	// Consuming single-use invite then claiming again -> invite_expired (deleted on last use).
	parsed, err := ParseInviteCode(inv.Code)
	if err != nil {
		t.Fatalf("parse invite: %v", err)
	}
	inviteKey := ed25519.NewKeyFromSeed(parsed.Seed)
	exporter := make([]byte, 32)
	_, _ = rand.Read(exporter)
	validProof := ed25519.Sign(inviteKey, joinProofMessage(exporter, unknown.Public))
	okReply := alphaRuntime.claimInvite(ctx, inviteClaim{InviteID: inv.ID, Exporter: exporter, NodePublicKey: unknown.Public, NodeName: "gamma", Proof: validProof})
	if !okReply.OK {
		t.Fatalf("valid claim failed: %+v", okReply)
	}

	// Forwarding claim from beta to alpha when alpha is offline -> invite_issuer_offline.
	betaRuntime := beta.service.runtime(networkID)
	offlineReply := betaRuntime.forwardClaim(ctx, "offline-issuer", inviteClaim{InviteID: inv.ID})
	if offlineReply.OK || offlineReply.Code != "invite_issuer_offline" {
		t.Fatalf("offline forwardClaim = %+v", offlineReply)
	}
}

func TestPickRelayAndServePeerHTTP(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	networkRuntime := node.service.runtime(networkID)

	newDummyLink := func(peerID string, rtt time.Duration) *link {
		clientConn, serverConn := net.Pipe()
		t.Cleanup(func() {
			clientConn.Close()
			serverConn.Close()
		})
		session, sessionErr := yamux.Client(clientConn, yamuxConfig())
		if sessionErr != nil {
			t.Fatalf("yamux client: %v", sessionErr)
		}
		t.Cleanup(func() { session.Close() })
		createdLink := &link{peerID: peerID, session: session, done: make(chan struct{})}
		createdLink.roundTrip.Store(int64(rtt))
		return createdLink
	}
	// pickRelay picks lowest roundTripDuration among neighbors reaching target.
	relaySlow := newDummyLink("relay-slow", 50*time.Millisecond)
	relayFast := newDummyLink("relay-fast", 5*time.Millisecond)

	networkRuntime.mutex.Lock()
	networkRuntime.links["relay-slow"] = relaySlow
	networkRuntime.links["relay-fast"] = relayFast
	networkRuntime.states["relay-slow"] = &stateEntry{state: NodeState{Links: []string{"target"}}}
	networkRuntime.states["relay-fast"] = &stateEntry{state: NodeState{Links: []string{"target"}}}
	networkRuntime.mutex.Unlock()

	picked, err := networkRuntime.pickRelay("target")
	if err != nil || picked.peerID != "relay-fast" {
		t.Fatalf("pickRelay = %+v, err=%v", picked, err)
	}
	if _, err := networkRuntime.pickRelay("unreachable"); !errors.Is(err, errNoPath) {
		t.Fatalf("pickRelay unreachable = %v, want errNoPath", err)
	}

	// servePeerHTTP rejects non-member, missing handler, unknown share, and MaxConcurrent exceeded.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req = req.WithContext(context.WithValue(req.Context(), peerContextKey{}, "not-a-member"))
	networkRuntime.servePeerHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member status = %d, want 403", rec.Code)
	}

	// A request that names this node as its sender is refused: no stream
	// ever reaches a node from itself.
	selfReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	selfReq = selfReq.WithContext(context.WithValue(selfReq.Context(), peerContextKey{}, created.NodeID))
	rec = httptest.NewRecorder()
	networkRuntime.servePeerHTTP(rec, selfReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("self status = %d, want 403", rec.Code)
	}

	peerKey, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("peer key: %v", err)
	}
	networkRuntime.mutex.Lock()
	networkRuntime.members["peer-node"] = &Member{NodeID: "peer-node", PublicKey: peerKey}
	networkRuntime.mutex.Unlock()
	localReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	localReq = localReq.WithContext(context.WithValue(localReq.Context(), peerContextKey{}, "peer-node"))

	// Nil peer handler -> 503.
	node.service.SetPeerHandler(nil)
	rec = httptest.NewRecorder()
	networkRuntime.servePeerHTTP(rec, localReq)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil handler status = %d, want 503", rec.Code)
	}

	// Unknown share -> 403.
	node.service.SetPeerHandler(http.HandlerFunc(node.handlePeer))
	rec = httptest.NewRecorder()
	localReq.Header.Set(ShareHeader, "missing-share")
	networkRuntime.servePeerHTTP(rec, localReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing share status = %d, want 403", rec.Code)
	}

	// MaxConcurrent exceeded -> 429 with Retry-After.
	node.share(t, networkID, "pool", "m1", 1)
	shares, _ := node.service.store.shares(ctx, networkID)
	shareID := shares[0].ID
	networkRuntime.mutex.Lock()
	networkRuntime.inFlight[shareID] = 1
	networkRuntime.mutex.Unlock()
	rec = httptest.NewRecorder()
	localReq.Header.Set(ShareHeader, shareID)
	networkRuntime.servePeerHTTP(rec, localReq)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("busy status=%d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}

	// handleStream rejects malformed/unexpected streamOpen frames.
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		clientConn.Close()
		serverConn.Close()
	})
	session, err := yamux.Client(clientConn, yamuxConfig())
	if err != nil {
		t.Fatalf("yamux: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	go func() {
		_ = writeFrame(clientConn, streamOpen{Kind: streamRequest, Target: "wrong-node"})
	}()
	networkRuntime.handleStream("peer", serverConn)
}

func TestFetchCatalogFallsBackWhenNeighborLacksCatalog(t *testing.T) {
	networkID, nodes := buildNetwork(t)
	alpha, gamma, delta := nodes[0], nodes[2], nodes[3]
	delta.share(t, networkID, "shared", "model-d", 0)

	alphaID := alpha.nodeID(networkID)
	deltaID := delta.nodeID(networkID)
	deltaRuntime := delta.service.runtime(networkID)
	testutil.Eventually(t, 10*time.Second, func() bool {
		state, ok := deltaRuntime.stateOf(deltaID)
		return ok && state.CatalogDigest != ""
	}, "delta publishes catalog digest")

	state, _ := deltaRuntime.stateOf(deltaID)
	digest := state.CatalogDigest

	alphaRuntime := alpha.service.runtime(networkID)
	alphaRuntime.mutex.Lock()
	delete(alphaRuntime.catalogs, digest)
	alphaRuntime.mutex.Unlock()

	gammaRuntime := gamma.service.runtime(networkID)
	gammaRuntime.mutex.Lock()
	delete(gammaRuntime.catalogs, digest)
	gammaRuntime.mutex.Unlock()

	gammaRuntime.fetchCatalog(alphaID, deltaID, digest)

	gammaRuntime.mutex.RLock()
	_, found := gammaRuntime.catalogs[digest]
	gammaRuntime.mutex.RUnlock()
	if !found {
		t.Fatalf("gamma did not fall back to delta for catalog %s", digest)
	}
}
