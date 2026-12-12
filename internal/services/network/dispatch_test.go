package network

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/hashicorp/yamux"
)

func TestDispatchErrorsAndBackoff(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()

	err := node.service.Dispatch(ctx, "network:missing", "custom:pool", "m1", func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	var providerErr *models.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable || providerErr.Code != apierrors.CodeModelUnavailable {
		t.Fatalf("missing runtime Dispatch = %v", err)
	}

	err = node.service.DispatchTo(ctx, "network:missing", "n1", "s1", func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("missing runtime DispatchTo = %v", err)
	}

	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	networkRuntime := node.service.runtime(networkID)

	err = node.service.Dispatch(ctx, created.ProviderID, "custom:pool", "m1", func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("empty candidates Dispatch = %v", err)
	}

	err = node.service.DispatchTo(ctx, created.ProviderID, "unknown-node", "s1", func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.Code != "node_unavailable" {
		t.Fatalf("unknown node DispatchTo = %v", err)
	}

	err = node.service.DispatchTo(ctx, created.ProviderID, created.NodeID, "missing-share", func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.Code != "node_unavailable" {
		t.Fatalf("unshared DispatchTo = %v", err)
	}

	node.share(t, networkID, "pool", "m1", 0)
	if err := networkRuntime.publishLocalState(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	state, ok := networkRuntime.stateOf(created.NodeID)
	if !ok || len(state.Offers) != 1 {
		t.Fatalf("expected 1 offer, got %+v", state)
	}
	shareID := state.Offers[0].ShareID

	// DispatchTo hits the pinned local offer.
	var hitShare string
	err = node.service.DispatchTo(ctx, created.ProviderID, created.NodeID, shareID, func(_ context.Context, target Target) (Next, error) {
		hitShare = target.ShareID
		return Next{}, nil
	})
	if err != nil || hitShare != shareID {
		t.Fatalf("DispatchTo hitShare=%q err=%v", hitShare, err)
	}

	// Next{Continue: false} stops immediately.
	sentinel := errors.New("bad request")
	calls := 0
	err = node.service.Dispatch(ctx, created.ProviderID, "custom:pool", "m1", func(context.Context, Target) (Next, error) {
		calls++
		return Next{Continue: false}, sentinel
	})
	if !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("stop early: err=%v calls=%d", err, calls)
	}

	// Canceled context stops before invoking attempt.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	calls = 0
	err = node.service.Dispatch(canceledCtx, created.ProviderID, "custom:pool", "m1", func(context.Context, Target) (Next, error) {
		calls++
		return Next{}, nil
	})
	if !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("canceled Dispatch: err=%v calls=%d", err, calls)
	}

	// Next{Stale: true} suppresses the offer until version advances.
	err = node.service.Dispatch(ctx, created.ProviderID, "custom:pool", "m1", func(context.Context, Target) (Next, error) {
		return Next{Continue: true, Stale: true}, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("stale attempt err=%v", err)
	}
	if remaining := networkRuntime.candidates("custom:pool", "m1"); len(remaining) != 0 {
		t.Fatalf("stale offer still listed: %+v", remaining)
	}
	networkRuntime.mutex.Lock()
	networkRuntime.states[created.NodeID].state.Version++
	networkRuntime.mutex.Unlock()
	if remaining := networkRuntime.candidates("custom:pool", "m1"); len(remaining) != 1 {
		t.Fatalf("offer did not return after version bump: %+v", remaining)
	}

	// Next{Path: true} on a remote node sets exponential pathDelay and clears on success.
	remoteID := "remotepathnode000000000000"
	chosen := candidate{nodeID: remoteID, version: 1, offer: Offer{ShareID: "rs", ProviderID: "p"}}
	_, err = networkRuntime.try(ctx, chosen, func(context.Context, Target) (Next, error) {
		return Next{Continue: true, Path: true}, errors.New("dial failed")
	})
	if err == nil {
		t.Fatal("expected error from path failure")
	}
	networkRuntime.mutex.RLock()
	firstDelay := networkRuntime.pathDelay[remoteID]
	mutedUntil := networkRuntime.pathMutes[remoteID]
	networkRuntime.mutex.RUnlock()
	if firstDelay != time.Second || !mutedUntil.After(time.Now().Add(-time.Second)) {
		t.Fatalf("first pathDelay=%v mutedUntil=%v", firstDelay, mutedUntil)
	}
	_, _ = networkRuntime.try(ctx, chosen, func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	networkRuntime.mutex.RLock()
	resetDelay := networkRuntime.pathDelay[remoteID]
	_, stillMuted := networkRuntime.pathMutes[remoteID]
	networkRuntime.mutex.RUnlock()
	if resetDelay != 0 || stillMuted {
		t.Fatalf("path backoff not cleared on success: delay=%v muted=%v", resetDelay, stillMuted)
	}
}

func TestCandidatesRankAndUpstreams(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkRuntime := node.service.runtime(created.ID)

	peerA := mustIdentity(t)
	peerB := mustIdentity(t)
	peerRemoved := mustIdentity(t)

	newDummyLink := func(peerID string) *link {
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
		return &link{peerID: peerID, session: session, done: make(chan struct{})}
	}

	networkRuntime.mutex.Lock()
	networkRuntime.members[peerA.NodeID] = &Member{NodeID: peerA.NodeID, PublicKey: peerA.Public, Name: "peerA"}
	networkRuntime.members[peerB.NodeID] = &Member{NodeID: peerB.NodeID, PublicKey: peerB.Public, Name: "peerB"}
	networkRuntime.members[peerRemoved.NodeID] = &Member{NodeID: peerRemoved.NodeID, PublicKey: peerRemoved.Public, Name: "removed", Removed: true}
	// Make peerA and peerB reachable via direct links.
	networkRuntime.links[peerA.NodeID] = newDummyLink(peerA.NodeID)
	networkRuntime.links[peerB.NodeID] = newDummyLink(peerB.NodeID)

	// Seed states: peerA offers u1 (2 nodes -> majority with peerB), peerB offers u1 + zero weight + muted.
	networkRuntime.states[peerA.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerA.NodeID, Version: 1, CatalogDigest: "cat-a",
		Offers: []Offer{
			{ShareID: "s1", ProviderID: "p1", CatalogKey: "openai", Upstream: "plugin:a/openai#openai", Models: []string{"gpt-4o"}, Weight: 3, InFlight: 0},
			{ShareID: "s0", ProviderID: "p0", CatalogKey: "openai", Upstream: "plugin:a/openai#openai", Models: []string{"gpt-4o"}, Weight: 0},
		},
	}}
	networkRuntime.states[peerB.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerB.NodeID, Version: 1, CatalogDigest: "missing-cat",
		Offers: []Offer{
			{ShareID: "s2", ProviderID: "p2", CatalogKey: "openai", Upstream: "plugin:a/openai#openai", Models: []string{"gpt-4o"}, Weight: 1, InFlight: 2},
			{ShareID: "s-muted", ProviderID: "p3", CatalogKey: "openai", Upstream: "plugin:a/openai#openai", Models: []string{"gpt-4o"}, Weight: 5},
		},
	}}
	networkRuntime.states[peerRemoved.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerRemoved.NodeID, Version: 1,
		Offers: []Offer{{ShareID: "sr", ProviderID: "pr", CatalogKey: "openai", Upstream: "plugin:z/openai#openai", Models: []string{"gpt-4o"}, Weight: 5}},
	}}
	networkRuntime.mutes[offerKey(peerB.NodeID, "s-muted")] = time.Now().Add(time.Minute)
	networkRuntime.catalogs["cat-a"] = Catalog{Shares: map[string][]models.ModelInfo{
		"s1": {{Name: "gpt-4o"}},
	}}
	networkRuntime.mutex.Unlock()

	candidates := networkRuntime.candidates("openai", "gpt-4o")
	if len(candidates) != 2 {
		t.Fatalf("candidates = %d, want 2: %+v", len(candidates), candidates)
	}
	ranked := networkRuntime.rank(candidates)
	if len(ranked) != 2 {
		t.Fatalf("ranked = %d, want 2", len(ranked))
	}
	if empty := networkRuntime.rank(nil); len(empty) != 0 {
		t.Fatalf("empty rank = %+v", empty)
	}
	if single := networkRuntime.rank(candidates[:1]); len(single) != 1 {
		t.Fatalf("single rank = %+v", single)
	}

	merged := networkRuntime.mergedModels()
	if len(merged) != 1 || merged[0].Name != "openai/gpt-4o" {
		t.Fatalf("merged = %+v", merged)
	}
	if plural(1, "node", "nodes") != "node" || plural(2, "node", "nodes") != "nodes" {
		t.Fatal("plural helper mismatch")
	}
}
