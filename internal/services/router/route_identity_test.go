package router

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// ctx.route of a plugin names the client token and where the request came
// from.
func TestHandlerMetadataNamesTokenAndOrigin(t *testing.T) {
	service, _, _, _ := setupRouterService(t)
	resolved := &provider.Resolved{Instance: &models.ProviderInstance{ID: "mock", TypeKey: "mock"}}
	token := &models.Grant{Subject: models.GrantSubjectToken, SubjectID: "token-1"}
	ctx := withRequester(context.Background(), token)
	// A virtual model member routes again without a grant.
	ctx = withRequester(ctx, nil)
	metadata := service.handlerMetadata(ctx, resolved, "mock/m", nil)
	if metadata.TokenID != "token-1" || metadata.Origin != "local" {
		t.Fatalf("client request = %+v", metadata)
	}

	share := &models.Grant{Subject: models.GrantSubjectNetwork, SubjectID: "network-1"}
	ctx = withRequester(requestsource.ContextWithPeerGrant(context.Background(), share), share)
	metadata = service.handlerMetadata(ctx, resolved, "mock/m", nil)
	if metadata.TokenID != "" || metadata.Origin != "network" {
		t.Fatalf("peer request = %+v", metadata)
	}
}
