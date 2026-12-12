package requestsource

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestPeerSourceComesOnlyWithGrant(t *testing.T) {
	if got := SourceFromContext(ContextWithSource(context.Background(), RequestSourcePeer)); got != RequestSourcePublic {
		t.Fatalf("peer source without grant = %v, want public", got)
	}
	if got := SourceFromContext(ContextWithPeerGrant(context.Background(), nil)); got != RequestSourcePublic {
		t.Fatalf("nil grant = %v, want public", got)
	}
	grant := &models.Grant{Subject: models.GrantSubjectNetwork, SubjectID: "network"}
	ctx := ContextWithPeerGrant(context.Background(), grant)
	if SourceFromContext(ctx) != RequestSourcePeer || PeerGrantFromContext(ctx) != grant {
		t.Fatal("peer grant does not round trip")
	}
	if !RunsForNetwork(ctx) {
		t.Fatal("a peer request lacks the network execution mark")
	}
}

func TestUnknownSourceReadsPublic(t *testing.T) {
	ctx := context.WithValue(context.Background(), contextKey{}, RequestSource(42))
	if got := SourceFromContext(ctx); got != RequestSourcePublic {
		t.Fatalf("unknown source = %v, want public", got)
	}
	if PeerGrantFromContext(ctx) != nil || RunsForNetwork(ctx) {
		t.Fatal("an unknown source carries peer state")
	}
}
