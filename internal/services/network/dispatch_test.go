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

func TestRunErrorsAndBackoff(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()

	err := node.service.Run(ctx, "custom:pool", "m1", nil, func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	var providerErr *models.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable || providerErr.Code != apierrors.CodeModelUnavailable {
		t.Fatalf("no candidate Run = %v", err)
	}

	err = node.service.RunOn(ctx, Pin{NetworkID: "missing", NodeID: "n1", ShareID: "s1"}, func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.Code != "node_unavailable" {
		t.Fatalf("missing network RunOn = %v", err)
	}

	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkRuntime := node.service.runtime(created.ID)

	err = node.service.RunOn(ctx, Pin{NetworkID: created.ID, NodeID: "unknown-node", ShareID: "s1"}, func(context.Context, Target) (Next, error) {
		return Next{}, nil
	})
	if !errors.As(err, &providerErr) || providerErr.Code != "node_unavailable" {
		t.Fatalf("unknown node RunOn = %v", err)
	}

	// The local leg runs alone when no peer offers the model.
	var local Target
	err = node.service.Run(ctx, "custom:pool", "m1", &LocalLeg{Weight: 2}, func(_ context.Context, target Target) (Next, error) {
		local = target
		return Next{}, nil
	})
	if err != nil || !local.Local || local.ProviderID != "custom:pool" {
		t.Fatalf("local leg target=%+v err=%v", local, err)
	}

	// Next{Continue: false} stops immediately.
	sentinel := errors.New("bad request")
	calls := 0
	err = node.service.Run(ctx, "custom:pool", "m1", &LocalLeg{Weight: 1}, func(context.Context, Target) (Next, error) {
		calls++
		return Next{Continue: false}, sentinel
	})
	if !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("stop early: err=%v calls=%d", err, calls)
	}

	// A canceled context stops before invoking the attempt.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	calls = 0
	err = node.service.Run(canceledCtx, "custom:pool", "m1", &LocalLeg{Weight: 1}, func(context.Context, Target) (Next, error) {
		calls++
		return Next{}, nil
	})
	if !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("canceled Run: err=%v calls=%d", err, calls)
	}

	// A muted local leg still runs when it is the only candidate.
	err = node.service.Run(ctx, "custom:pool", "m1", &LocalLeg{Weight: 1}, func(context.Context, Target) (Next, error) {
		return Next{Continue: true, Mute: time.Minute}, sentinel
	})
	if !errors.Is(err, sentinel) || !node.service.localMuted("custom:pool") {
		t.Fatalf("local mute: err=%v muted=%v", err, node.service.localMuted("custom:pool"))
	}
	calls = 0
	if err := node.service.Run(ctx, "custom:pool", "m1", &LocalLeg{Weight: 1}, func(context.Context, Target) (Next, error) {
		calls++
		return Next{}, nil
	}); err != nil || calls != 1 || node.service.localMuted("custom:pool") {
		t.Fatalf("muted only leg: err=%v calls=%d muted=%v", err, calls, node.service.localMuted("custom:pool"))
	}

	// Next{Path: true} on a peer sets exponential pathDelay and clears on success.
	remoteID := "remotepathnode000000000000"
	chosen := candidate{runtime: networkRuntime, nodeID: remoteID, version: 1, offer: Offer{ShareID: "rs", ProviderID: "p"}}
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
	_, delayKept := networkRuntime.pathDelay[remoteID]
	networkRuntime.mutex.RUnlock()
	if resetDelay != 0 || stillMuted || delayKept {
		t.Fatalf("path backoff not cleared on success: delay=%v muted=%v kept=%v", resetDelay, stillMuted, delayKept)
	}

	// A new mute drops the mutes that already ended.
	endedKey := offerKey(remoteID, "gone-share")
	networkRuntime.mutex.Lock()
	networkRuntime.mutes[endedKey] = time.Now().Add(-time.Second)
	networkRuntime.mutex.Unlock()
	_, _ = networkRuntime.try(ctx, chosen, func(context.Context, Target) (Next, error) {
		return Next{Continue: true, Mute: time.Minute}, errors.New("busy")
	})
	networkRuntime.mutex.RLock()
	_, endedKept := networkRuntime.mutes[endedKey]
	_, newMuted := networkRuntime.mutes[offerKey(remoteID, "rs")]
	networkRuntime.mutex.RUnlock()
	if endedKept || !newMuted {
		t.Fatalf("mutes: ended kept=%v new held=%v", endedKept, newMuted)
	}
}

func TestCandidatesRankAndUpstreams(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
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

	const upstream = "plugin:a/openai#openai"
	exhaustedUntil := time.Now().Add(time.Hour)
	networkRuntime.mutex.Lock()
	networkRuntime.members[peerA.NodeID] = &Member{NodeID: peerA.NodeID, PublicKey: peerA.Public, Name: "peerA"}
	networkRuntime.members[peerB.NodeID] = &Member{NodeID: peerB.NodeID, PublicKey: peerB.Public, Name: "peerB"}
	networkRuntime.members[peerRemoved.NodeID] = &Member{NodeID: peerRemoved.NodeID, PublicKey: peerRemoved.Public, Name: "removed", Removed: true}
	networkRuntime.links[peerA.NodeID] = newDummyLink(peerA.NodeID)
	networkRuntime.links[peerB.NodeID] = newDummyLink(peerB.NodeID)
	networkRuntime.states[peerA.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerA.NodeID, Version: 1, CatalogDigest: "cat-a",
		Offers: []Offer{
			{ShareID: "s1", ProviderID: "openai", ProviderName: "OpenAI", Upstream: upstream, Models: []string{"gpt-4o"}, Weight: 3},
			{ShareID: "s0", ProviderID: "openai", Upstream: upstream, Models: []string{"gpt-4o"}, Weight: 0},
		},
	}}
	networkRuntime.states[peerB.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerB.NodeID, Version: 1, CatalogDigest: "missing-cat",
		Offers: []Offer{
			{ShareID: "s2", ProviderID: "openai", Upstream: upstream, Models: []string{"gpt-4o"}, Weight: 1, InFlight: 2},
			{ShareID: "s-muted", ProviderID: "openai", Upstream: upstream, Models: []string{"gpt-4o"}, Weight: 5},
			{ShareID: "s-exhausted", ProviderID: "openai", Upstream: upstream, Models: []string{"gpt-4o"}, Weight: 5, Capacity: map[string]Capacity{allModels: {Exhausted: true, ResetsAt: &exhaustedUntil}}},
		},
	}}
	networkRuntime.states[peerRemoved.NodeID] = &stateEntry{state: NodeState{
		NodeID: peerRemoved.NodeID, Version: 1,
		Offers: []Offer{{ShareID: "sr", ProviderID: "openai", Upstream: "plugin:z/openai#openai", Models: []string{"gpt-4o"}, Weight: 5}},
	}}
	networkRuntime.mutes[offerKey(peerB.NodeID, "s-muted")] = time.Now().Add(time.Minute)
	networkRuntime.catalogs["cat-a"] = Catalog{Shares: map[string][]models.ModelInfo{
		"s1": {{Name: "gpt-4o"}},
	}}
	networkRuntime.mutex.Unlock()

	candidates, mutedUntil := networkRuntime.candidates("openai", "gpt-4o")
	if len(candidates) != 2 || mutedUntil.IsZero() {
		t.Fatalf("candidates = %d muted=%v, want 2 and a muted offer: %+v", len(candidates), mutedUntil, candidates)
	}
	ranked := node.service.rank(append(candidates, candidate{offer: Offer{ProviderID: "openai", Weight: 2}}))
	if len(ranked) != 3 {
		t.Fatalf("ranked = %d, want 3", len(ranked))
	}
	if empty := node.service.rank(nil); len(empty) != 0 {
		t.Fatalf("empty rank = %+v", empty)
	}

	peerModels := node.service.PeerModels("openai")
	if len(peerModels) != 1 || peerModels[0].Name != "gpt-4o" || peerModels[0].Nodes != 1 {
		t.Fatalf("peer models = %+v", peerModels)
	}
	if offered := node.service.OfferedProviders(); offered["openai"] != "OpenAI" || len(offered) != 1 {
		t.Fatalf("offered providers = %+v", offered)
	}
	if nodes := node.service.NodesOffering("openai"); nodes != 2 {
		t.Fatalf("nodes offering = %d, want 2", nodes)
	}

	// Every offer muted: the pool answers with a rate limit and a retry delay.
	networkRuntime.mutex.Lock()
	networkRuntime.mutes[offerKey(peerA.NodeID, "s1")] = time.Now().Add(30 * time.Second)
	networkRuntime.mutes[offerKey(peerB.NodeID, "s2")] = time.Now().Add(30 * time.Second)
	networkRuntime.mutex.Unlock()
	if !node.service.Offered("openai", "gpt-4o") {
		t.Fatal("muted offers no longer count as offered")
	}
	err = node.service.Run(ctx, "openai", "gpt-4o", nil, func(context.Context, Target) (Next, error) {
		t.Fatal("a muted offer ran")
		return Next{}, nil
	})
	var providerErr *models.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusTooManyRequests || providerErr.Headers["Retry-After"] == "" {
		t.Fatalf("all muted Run = %v", err)
	}
}
