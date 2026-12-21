package router

import (
	"context"
	"errors"
	"net/http"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/util"
	networkadapter "github.com/TheSlopMachine/llm-router/providers/network"
)

// fakePeers offers every model of one provider id and runs the local leg
// when the pool hands it one. It records what the pool asked for.
type fakePeers struct {
	providerID string
	offered    bool
	runs       int
	local      *network.LocalLeg
}

func (peers *fakePeers) Offered(providerID, _ string) bool {
	return peers.offered && providerID == peers.providerID
}

func (peers *fakePeers) Run(ctx context.Context, providerID, modelName string, local *network.LocalLeg, attempt network.AttemptFunc) error {
	peers.runs++
	peers.local = local
	if local == nil {
		return &models.ProviderError{StatusCode: http.StatusTooManyRequests, Code: apierrors.CodeRateLimit, Message: "peer is busy"}
	}
	_, err := attempt(ctx, network.Target{Local: true, ProviderID: providerID})
	return err
}

func (peers *fakePeers) RunOn(context.Context, network.Pin, network.AttemptFunc) error {
	return errors.New("no pinned offers")
}

func (peers *fakePeers) UsableKeys(_ context.Context, credentials []*models.Credential) ([]string, error) {
	output := []string{}
	for _, credential := range credentials {
		output = append(output, credential.ID)
	}
	return output, nil
}

// With a peer offering the same provider id, the local keys join the pool
// as one leg weighted by their count.
func TestPoolAddsLocalKeysAsOneLeg(t *testing.T) {
	routerService, credentials, modelInfo, _ := setupRouterService(t)
	addRouterCredential(t, credentials, "first", "key-1")
	addRouterCredential(t, credentials, "second", "key-2")
	if err := modelInfo.PutSnapshot(context.Background(), "mock", []models.ModelInfo{{Name: "test-model"}}, util.Now()); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	peers := &fakePeers{providerID: "mock", offered: true}
	routerService.SetNetwork(peers)
	if _, err := routerService.Complete(context.Background(), chatRequest("mock/test-model"), nil); err != nil {
		t.Fatalf("pooled request: %v", err)
	}
	if peers.runs != 1 || peers.local == nil || peers.local.Weight != 2 || len(peers.local.Credentials) != 2 {
		t.Fatalf("runs=%d local=%+v, want one pooled run with a local leg of weight 2", peers.runs, peers.local)
	}
}

// A model only peers offer has no local leg, even on a local provider.
func TestPoolSkipsLocalLegForPeerOnlyModel(t *testing.T) {
	routerService, credentials, modelInfo, _ := setupRouterService(t)
	addRouterCredential(t, credentials, "first", "key-1")
	if err := modelInfo.PutSnapshot(context.Background(), "mock", []models.ModelInfo{{Name: "local-model"}}, util.Now()); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	peers := &fakePeers{providerID: "mock", offered: true}
	routerService.SetNetwork(peers)
	_, err := routerService.Complete(context.Background(), chatRequest("mock/peer-model"), nil)
	if peers.runs != 1 || peers.local != nil {
		t.Fatalf("runs=%d local=%+v, want a pooled run with no local leg", peers.runs, peers.local)
	}
	if apiError := apierrors.ToAPIError(err); apiError.Code != apierrors.CodeRateLimit {
		t.Fatalf("err = %v, want the peer answer", err)
	}
}

// A token limited to keys it cannot use here still reaches peers; without
// peers the key rule denies as before.
func TestPoolAddsPeersForTokenWithoutUsableKeys(t *testing.T) {
	routerService, credentials, _, _ := setupRouterService(t)
	addRouterCredential(t, credentials, "first", "key-1")
	grant := (&models.RouterToken{ID: "client", Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, CredentialScopes: []models.CredentialScope{{ProviderID: "mock", CredentialIDs: []string{"other-key"}}}}}).Grant()

	if _, err := routerService.Complete(context.Background(), chatRequest("mock/test-model"), grant); !errors.Is(err, apierrors.ErrCredentialNotAllowed) {
		t.Fatalf("without peers err = %v, want credential not allowed", err)
	}
	peers := &fakePeers{providerID: "mock", offered: true}
	routerService.SetNetwork(peers)
	if _, err := routerService.Complete(context.Background(), chatRequest("mock/test-model"), grant); err == nil || peers.runs != 1 || peers.local != nil {
		t.Fatalf("with peers runs=%d local=%+v err=%v, want a pooled run with no local leg", peers.runs, peers.local, err)
	}
}

// A disabled model blocks the pool before any leg runs.
func TestPoolHonorsLocalDisable(t *testing.T) {
	routerService, credentials, modelInfo, _ := setupRouterService(t)
	addRouterCredential(t, credentials, "first", "key-1")
	if err := modelInfo.SetOverride(context.Background(), models.ModelOverride{ProviderID: "mock", Name: "test-model", Disabled: true}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	peers := &fakePeers{providerID: "mock", offered: true}
	routerService.SetNetwork(peers)
	if _, err := routerService.Complete(context.Background(), chatRequest("mock/test-model"), nil); !errors.Is(err, apierrors.ErrModelDisabled) || peers.runs != 0 {
		t.Fatalf("runs=%d err=%v, want a disabled model and no pooled run", peers.runs, err)
	}
}

// A request that runs for a network uses the local leg only, and a
// network-backed row refuses it.
func TestPoolStaysLocalUnderNetworkMark(t *testing.T) {
	routerService, credentials, _, _ := setupRouterService(t)
	addRouterCredential(t, credentials, "first", "key-1")
	routerService.providerService.RegisterGoAdapter(networkadapter.New())
	if err := routerService.providerService.EnsureNetworkBacked(context.Background(), "kiro", "Kiro"); err != nil {
		t.Fatalf("network-backed row: %v", err)
	}
	peers := &fakePeers{providerID: "mock", offered: true}
	routerService.SetNetwork(peers)
	everything := &models.Grant{Subject: models.GrantSubjectNetwork, SubjectID: "network", Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true}}
	ctx := requestsource.ContextWithPeerGrant(context.Background(), everything)

	if _, err := routerService.Complete(ctx, chatRequest("mock/test-model"), everything); err != nil || peers.runs != 0 {
		t.Fatalf("peer request runs=%d err=%v, want the local leg alone", peers.runs, err)
	}
	if _, err := routerService.Complete(ctx, chatRequest("kiro/glm-5"), everything); !errors.Is(err, apierrors.ErrNetworkReentry) {
		t.Fatalf("peer request for a network-backed row = %v, want network reentry", err)
	}
	if apiError := apierrors.ToAPIError(apierrors.ErrNetworkReentry); apiError.Code != apierrors.CodeNetworkReentry {
		t.Fatalf("wire code = %q, want %q", apiError.Code, apierrors.CodeNetworkReentry)
	}
}

// A network-backed row with no peer offer answers model_unavailable.
func TestNetworkBackedRowWithoutOffers(t *testing.T) {
	routerService, _, _, _ := setupRouterService(t)
	routerService.providerService.RegisterGoAdapter(networkadapter.New())
	if err := routerService.providerService.EnsureNetworkBacked(context.Background(), "kiro", "Kiro"); err != nil {
		t.Fatalf("network-backed row: %v", err)
	}
	_, err := routerService.Complete(context.Background(), chatRequest("kiro/glm-5"), nil)
	var providerError *models.ProviderError
	if !errors.As(err, &providerError) || providerError.Code != apierrors.CodeModelUnavailable {
		t.Fatalf("err = %v, want model_unavailable", err)
	}
}
