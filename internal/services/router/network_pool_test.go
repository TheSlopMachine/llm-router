package router

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
	networkadapter "github.com/TheSlopMachine/llm-router/providers/network"
)

const pooledModel = models.ModelId("custom:pool/m")

// poolNode is one router of a two-router network: its own upstream mock
// answers with the node name, and its peer API runs requests through its
// own router the way the /v1 peer branch does.
type poolNode struct {
	name        string
	router      *Service
	providers   *provider.GormService
	credentials *credential.GormService
	modelInfo   *modelinfo.GormService
	network     *network.Service
	server      *httptest.Server
	limited     atomic.Bool
	answered    atomic.Int64
}

func newPoolNode(t *testing.T, name string, public bool) *poolNode {
	t.Helper()
	node := &poolNode{name: name}
	database := testutil.SetupTestSQLite(t)
	node.providers = provider.NewGorm(database)
	upstream := testutil.NewMockAdapter(provider.TypeCustom).
		WithCompleteFunc(func(_ context.Context, _ []*models.Credential, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
			if node.limited.Load() {
				return nil, &models.ProviderError{StatusCode: http.StatusTooManyRequests, Code: apierrors.CodeRateLimit, Message: "slow down", Headers: map[string]string{"Retry-After": "30"}}
			}
			node.answered.Add(1)
			return &models.ChatCompletionResponse{ID: name, Model: string(request.Model), Choices: []models.ChatCompletionChoice{{Message: models.ChatMessage{Role: "assistant", Content: name}, FinishReason: "stop"}}}, nil
		}).
		WithCompleteStreamFunc(func(_ context.Context, _ []*models.Credential, _ *models.ChatCompletionRequest, writer io.Writer) error {
			node.answered.Add(1)
			_, err := io.WriteString(writer, "data: {\"id\":\""+name+"\"}\n\n")
			return err
		})
	node.providers.RegisterGoAdapter(upstream)
	node.providers.RegisterGoAdapter(networkadapter.New())
	node.credentials = credential.NewGorm(database, node.providers)
	node.modelInfo = modelinfo.NewGorm(database, node.providers, node.credentials, time.Hour)
	node.router = New(node.providers, node.credentials, node.modelInfo, videojobs.New(database), nil, nil, nil)
	node.network = network.New(network.Dependencies{Database: database, Providers: node.providers, Credentials: node.credentials, ModelInfo: node.modelInfo, RouterVersion: "test", NodeName: name})
	node.network.SetPeerHandler(http.HandlerFunc(node.servePeer))
	node.providers.SetNetworkOffers(node.network.OffersProvider)
	node.modelInfo.SetPeerCatalog(node.network.PeerModels)
	node.router.SetNetwork(node.network)
	if public {
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+network.LinkPath, node.network.HandleLink)
		node.server = httptest.NewServer(mux)
		t.Cleanup(node.server.Close)
	}
	if err := node.network.Start(context.Background()); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(node.network.Stop)
	return node
}

// servePeer runs one peer chat request under the share grant.
func (node *poolNode) servePeer(w http.ResponseWriter, r *http.Request) {
	var request models.ChatCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	grant := requestsource.PeerGrantFromContext(r.Context())
	if request.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		if err := node.router.CompleteStream(r.Context(), &request, w, grant); err != nil {
			writePeerFailure(w, err)
		}
		return
	}
	response, err := node.router.Complete(r.Context(), &request, grant)
	if err != nil {
		writePeerFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func writePeerFailure(w http.ResponseWriter, err error) {
	mapped := apierrors.ToAPIError(err)
	var providerError *models.ProviderError
	if errors.As(err, &providerError) {
		apierrors.WriteResponseHeaders(w, providerError.Headers)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(mapped.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": err.Error(), "code": mapped.Code}})
}

// addPool gives the node its own custom:pool provider with one key and the
// cached model.
func (node *poolNode) addPool(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	instance, err := node.providers.Create(ctx, provider.CreateOptions{Name: "pool", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://upstream.example/v1"}})
	if err != nil || instance.ID != "custom:pool" {
		t.Fatalf("create pool on %s: %+v %v", node.name, instance, err)
	}
	if _, err := node.credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "key", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0123"}}); err != nil {
		t.Fatalf("add key on %s: %v", node.name, err)
	}
	if err := node.modelInfo.PutSnapshot(ctx, instance.ID, []models.ModelInfo{{Name: "m"}}, util.Now()); err != nil {
		t.Fatalf("store models on %s: %v", node.name, err)
	}
}

// buildPoolNetwork joins an outbound-only beta to a reachable alpha, and
// alpha shares its custom:pool.
func buildPoolNetwork(t *testing.T) (*poolNode, *poolNode) {
	t.Helper()
	ctx := context.Background()
	alpha := newPoolNode(t, "alpha", true)
	beta := newPoolNode(t, "beta", false)
	created, err := alpha.network.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	address := alpha.server.URL
	if _, err := alpha.network.Update(ctx, created.ID, models.NetworkUpdateInput{PublicAddress: &address}); err != nil {
		t.Fatalf("set address: %v", err)
	}
	invite, err := alpha.network.CreateInvite(ctx, created.ID)
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	if _, err := beta.network.Join(ctx, models.NetworkJoinInput{Invite: invite.Code}); err != nil {
		t.Fatalf("join: %v", err)
	}
	alpha.addPool(t)
	if _, err := alpha.network.CreateShare(ctx, created.ID, models.NetworkShareInput{ProviderID: "custom:pool", AllModels: true, AllCredentials: true}); err != nil {
		t.Fatalf("share: %v", err)
	}
	testutil.Eventually(t, 30*time.Second, func() bool { return beta.network.Offered("custom:pool", "m") }, "alpha's offer reaches beta")
	return alpha, beta
}

func answer(response *models.ChatCompletionResponse) string {
	if response == nil || len(response.Choices) == 0 {
		return ""
	}
	return response.Choices[0].Message.Content
}

// A router without the provider serves its models on the peer that shares
// it, unary and streamed.
func TestPoolRunsPeerOnlyProvider(t *testing.T) {
	alpha, beta := buildPoolNetwork(t)
	testutil.Eventually(t, 30*time.Second, func() bool {
		instance, err := beta.providers.Get(context.Background(), "custom:pool")
		return err == nil && instance.TypeKey == provider.TypeNetwork
	}, "beta gets a network-backed row")
	response, err := beta.router.Complete(context.Background(), chatRequest(string(pooledModel)), nil)
	if err != nil || answer(response) != "alpha" || response.Model != string(pooledModel) {
		t.Fatalf("response = %+v, err=%v, want alpha's answer under the same id", response, err)
	}
	streamed := &strings.Builder{}
	stream := chatRequest(string(pooledModel))
	stream.Stream = true
	if err := beta.router.CompleteStream(context.Background(), stream, streamed, nil); err != nil || !strings.Contains(streamed.String(), `"id":"alpha"`) {
		t.Fatalf("stream = %q, err=%v, want alpha's stream", streamed.String(), err)
	}
	if alpha.answered.Load() != 2 {
		t.Fatalf("alpha answered %d, want 2", alpha.answered.Load())
	}
	// Disabling the model here blocks it for this router's clients, even
	// though only the peer serves it.
	if err := beta.modelInfo.SetOverride(context.Background(), models.ModelOverride{ProviderID: "custom:pool", Name: "m", Disabled: true}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := beta.router.Complete(context.Background(), chatRequest(string(pooledModel)), nil); !errors.Is(err, apierrors.ErrModelDisabled) {
		t.Fatalf("disabled peer-only model = %v, want model disabled", err)
	}
	if alpha.answered.Load() != 2 {
		t.Fatalf("alpha answered %d after the disable, want 2", alpha.answered.Load())
	}
}

// A router with its own provider pools its key with the peer's: both
// answer, and a rate-limited peer leaves the requests to the local key.
func TestPoolBalancesLocalAndPeerKeys(t *testing.T) {
	alpha, beta := buildPoolNetwork(t)
	testutil.Eventually(t, 30*time.Second, func() bool {
		_, err := beta.providers.Get(context.Background(), "custom:pool")
		return err == nil
	}, "beta gets a network-backed row")
	beta.addPool(t)
	for range 40 {
		if _, err := beta.router.Complete(context.Background(), chatRequest(string(pooledModel)), nil); err != nil {
			t.Fatalf("pooled request: %v", err)
		}
	}
	if alpha.answered.Load() == 0 || beta.answered.Load() == 0 {
		t.Fatalf("alpha answered %d, beta %d, want both keys used", alpha.answered.Load(), beta.answered.Load())
	}

	alpha.limited.Store(true)
	before := beta.answered.Load()
	for range 10 {
		response, err := beta.router.Complete(context.Background(), chatRequest(string(pooledModel)), nil)
		if err != nil || answer(response) != "beta" {
			t.Fatalf("response = %+v, err=%v, want the local key while alpha is rate-limited", response, err)
		}
	}
	if beta.answered.Load()-before != 10 {
		t.Fatalf("beta answered %d of 10 while alpha was limited", beta.answered.Load()-before)
	}
}
