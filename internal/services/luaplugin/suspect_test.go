package luaplugin

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const suspectPluginSource = `--- @plugin Suspect Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("suspect-type", {
  credential_schema = {
    { type = "secret", name = "api_key", label = "API Key" },
  },
  complete = function(ctx, request)
    llm_router.credentials.list()
    local mode = request.model_name
    if mode == "rejected" then return nil, { message = "rejected key", code = "auth_error", status = 401 } end
    if mode == "bad-request" then return nil, { message = "bad", code = "invalid_request_error", status = 400 } end
    if mode == "missing" then return nil, { message = "gone", code = "not_found", status = 404 } end
    if mode == "crash" then error("boom") end
    return {
      id = "r", object = "chat.completion", created = 1, model = request.model,
      choices = { { index = 0, message = { role = "assistant", content = "ok" }, finish_reason = "stop" } },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }, nil
  end,
})
`

// recordingTrigger records the credentials marked suspect.
type recordingTrigger struct {
	mutex    sync.Mutex
	suspects []string
}

func (r *recordingTrigger) SuspectFailed(_, _, credentialID string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	r.suspects = append(r.suspects, credentialID)
}

func (r *recordingTrigger) take() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	suspects := r.suspects
	r.suspects = nil
	slices.Sort(suspects)
	return suspects
}

func TestTrafficFailureSuspectsReadCredentials(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(suspectPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	store := &lifecycleStore{creds: map[string]*models.Credential{}, parks: map[string]*models.ParkEntry{}}
	for _, id := range []string{"c1", "c2", "parked", "denied"} {
		store.creds[id] = &models.Credential{ID: id, ProviderID: "suspect-type", Data: map[string]any{"api_key": "k"}}
	}
	store.parks["parked"] = &models.ParkEntry{CredentialID: "parked", Until: time.Now().Add(time.Hour)}
	service.SetCredentialAccess(
		store.list,
		func(ctx context.Context, id string) (*models.Credential, error) { return store.creds[id], nil },
		func(ctx context.Context, id string, data map[string]any) error { return nil },
	)
	wireParks(service, store)
	trigger := &recordingTrigger{}
	service.SetHealthTrigger(trigger)

	call := func(mode string, traffic bool) {
		t.Helper()
		metadata := HandlerMeta{
			ProviderID:         "suspect-type",
			TypeKey:            "suspect-type",
			Model:              models.ModelId("suspect-type/" + mode),
			AllowedCredentials: []string{"c1", "c2", "parked"},
			Traffic:            traffic,
		}
		_, _ = service.Complete(context.Background(), metadata, &models.ChatCompletionRequest{Model: metadata.Model})
	}

	call("rejected", true)
	if got := trigger.take(); !slices.Equal(got, []string{"c1", "c2"}) {
		t.Fatalf("rejected request suspects %v, want the listed keys only", got)
	}
	for _, mode := range []string{"bad-request", "missing", "crash", "ok"} {
		call(mode, true)
		if got := trigger.take(); len(got) != 0 {
			t.Fatalf("%s request suspects %v, want none", mode, got)
		}
	}
	call("rejected", false)
	if got := trigger.take(); len(got) != 0 {
		t.Fatalf("call outside client traffic suspects %v, want none", got)
	}
}
