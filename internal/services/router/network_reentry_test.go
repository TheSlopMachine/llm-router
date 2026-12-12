package router

import (
	"context"
	"errors"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// TestNetworkProviderRoutesWithoutCredentials pins the success path: a
// client request reaches the network backend although the network provider
// holds no keys of its own.
func TestNetworkProviderRoutesWithoutCredentials(t *testing.T) {
	routerService, _, _, _ := setupRouterService(t)
	called := false
	networkAdapter := testutil.NewMockAdapter(provider.TypeNetwork).WithCompleteFunc(func(_ context.Context, credentials []*models.Credential, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
		called = true
		if len(credentials) != 0 {
			t.Errorf("network backend got %d credentials, want none", len(credentials))
		}
		return &models.ChatCompletionResponse{ID: "network", Model: string(request.Model), Choices: []models.ChatCompletionChoice{{Message: models.ChatMessage{Role: "assistant", Content: "pong"}, FinishReason: "stop"}}}, nil
	})
	routerService.providerService.RegisterGoAdapter(networkAdapter)
	providerID, err := routerService.providerService.EnsureNetworkProvider(context.Background(), "lab", "Lab", "network")
	if err != nil {
		t.Fatalf("create network provider: %v", err)
	}
	token := (&models.RouterToken{ID: "client", Rules: models.AccessRules{AllowedProviders: []string{providerID}, AllowAllModels: true}}).Grant()
	request := &models.ChatCompletionRequest{Model: models.ModelId(providerID + "/custom:pool/model"), Messages: []models.ChatMessage{{Role: "user", Content: "ping"}}}
	if _, err := routerService.Complete(context.Background(), request, token); err != nil {
		t.Fatalf("client request into a network = %v, want success", err)
	}
	if !called {
		t.Fatal("the network backend was not called")
	}
}

// TestNetworkReentryIsRefused pins the guard on its own: a grant that
// allows the network provider still cannot route into it while the request
// runs for a network.
func TestNetworkReentryIsRefused(t *testing.T) {
	routerService, _, _, _ := setupRouterService(t)
	networkAdapter := testutil.NewMockAdapter(provider.TypeNetwork)
	routerService.providerService.RegisterGoAdapter(networkAdapter)
	providerID, err := routerService.providerService.EnsureNetworkProvider(context.Background(), "lab", "Lab", "network")
	if err != nil {
		t.Fatalf("create network provider: %v", err)
	}
	everything := &models.Grant{Subject: models.GrantSubjectNetwork, SubjectID: "network", Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true}}
	request := &models.ChatCompletionRequest{Model: models.ModelId(providerID + "/custom:pool/model"), Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}

	ctx := requestsource.ContextWithPeerGrant(context.Background(), everything)
	if _, err := routerService.Complete(ctx, request, everything); !errors.Is(err, apierrors.ErrNetworkReentry) {
		t.Fatalf("peer request into a network = %v, want network reentry", err)
	}
	if apiError := apierrors.ToAPIError(apierrors.ErrNetworkReentry); apiError.Code != apierrors.CodeNetworkReentry {
		t.Fatalf("wire code = %q, want %q", apiError.Code, apierrors.CodeNetworkReentry)
	}
}
