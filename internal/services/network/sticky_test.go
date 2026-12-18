package network

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
)

func TestOrderStickyCandidatesPinsSessionOnly(t *testing.T) {
	t.Parallel()
	service := &Service{}
	peerA := candidate{runtime: &runtime{id: "net-1"}, nodeID: "node-a", offer: Offer{ProviderID: "openrouter", ShareID: "share-a"}}
	peerB := candidate{runtime: &runtime{id: "net-1"}, nodeID: "node-b", offer: Offer{ProviderID: "openrouter", ShareID: "share-b"}}
	local := candidate{offer: Offer{ProviderID: "openrouter", Weight: 1}}
	ranked := []candidate{local, peerA, peerB}

	// Without a session peer, ranked order stays untouched for load balancing.
	unchanged := service.orderStickyCandidates(context.Background(), ranked)
	if unchanged[0].runtime != nil {
		t.Fatalf("expected ranked local-first order without session, got %+v", unchanged[0])
	}

	// With a session peer recorded, that peer moves to the front.
	tracker := dialogue.NewTracker(nil, nil)
	session := tracker.Acquire(context.Background(), "conv-1", nil)
	ctx := dialogue.WithSession(context.Background(), session)
	service.rememberStickyTarget(ctx, peerB)
	orderedSession := service.orderStickyCandidates(ctx, ranked)
	if orderedSession[0].nodeID != "node-b" {
		t.Fatalf("expected peerB first for session, got %+v", orderedSession[0])
	}

	// Local winner pins subsequent turns of the same session to local.
	service.rememberStickyTarget(ctx, local)
	orderedLocal := service.orderStickyCandidates(ctx, ranked)
	if orderedLocal[0].runtime != nil {
		t.Fatalf("expected local first for session, got %+v", orderedLocal[0])
	}
}
