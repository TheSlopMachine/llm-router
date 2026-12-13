package router

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const suspectModelPluginSource = `--- @plugin Suspect Model
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("suspect-model-type", {
  complete = function(ctx, request)
    local mode = request.model_name
    if mode == "missing" then return nil, { message = "gone", code = "not_found", status = 404 } end
    if mode == "unavailable" then return nil, { message = "no access", code = "model_unavailable", status = 403 } end
    if mode == "limited" then return nil, { message = "slow down", code = "rate_limit", status = 429 } end
    return nil, { message = "bad", code = "invalid_request_error", status = 400 }
  end,
})
`

// recordingVerifier records the models handed to the model check.
type recordingVerifier struct {
	mutex    sync.Mutex
	suspects []string
}

func (r *recordingVerifier) SuspectModel(providerID, modelName, endpoint string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	r.suspects = append(r.suspects, providerID+"/"+modelName+"@"+endpoint)
}

func (r *recordingVerifier) take() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	suspects := r.suspects
	r.suspects = nil
	return suspects
}

func TestFailedRequestSuspectsModelOnModelCodes(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providerService := provider.NewGorm(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	providerService.SetLuaService(luaService)
	if _, err := luaService.InstallSQLite(ctx, []byte(suspectModelPluginSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Suspect", TypeKey: "suspect-model-type"}); err != nil {
		t.Fatalf("create provider: %v", err)
	}
	mock := testutil.NewMockAdapter("mock").WithCompleteFunc(func(ctx context.Context, creds []*models.Credential, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
		return nil, &models.ProviderError{StatusCode: 404, Code: "not_found", Message: "gone"}
	})
	providerService.RegisterGoAdapter(mock)
	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Mock", TypeKey: "mock"}); err != nil {
		t.Fatalf("create mock provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	addRouterCredential(t, credentialService, "key", "k")
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	routerService := New(providerService, credentialService, modelInfoService, videojobs.New(database), nil, nil, slog.Default())
	verifier := &recordingVerifier{}
	routerService.SetModelVerifier(verifier)

	complete := func(model models.ModelId) {
		t.Helper()
		if _, err := routerService.Complete(ctx, &models.ChatCompletionRequest{Model: model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}, nil); err == nil {
			t.Fatalf("%s: want a failure", model)
		}
	}

	complete("suspect-model-type/missing")
	complete("suspect-model-type/unavailable")
	want := []string{"suspect-model-type/missing@chat", "suspect-model-type/unavailable@chat"}
	if got := verifier.take(); !slices.Equal(got, want) {
		t.Fatalf("suspects = %v, want %v", got, want)
	}
	complete("suspect-model-type/limited")
	complete("suspect-model-type/bad-request")
	complete("mock/missing")
	if got := verifier.take(); len(got) != 0 {
		t.Fatalf("suspects = %v, want none for key, client and Go backend failures", got)
	}
}
