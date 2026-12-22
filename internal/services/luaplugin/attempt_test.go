package luaplugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// memoryCredentials is an in-memory CredentialStore.
type memoryCredentials struct {
	mutex       sync.Mutex
	credentials map[string]*models.Credential
	parks       map[string][]Park
	order       []string
}

func newMemoryCredentials(credentials ...*models.Credential) *memoryCredentials {
	store := &memoryCredentials{credentials: map[string]*models.Credential{}, parks: map[string][]Park{}}
	for _, credential := range credentials {
		store.credentials[credential.ID] = credential
		store.order = append(store.order, credential.ID)
	}
	return store
}

func (store *memoryCredentials) List(_ context.Context, providerID string) ([]*models.Credential, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	var result []*models.Credential
	for _, id := range store.order {
		if credential := store.credentials[id]; credential.ProviderID == providerID {
			copied := *credential
			result = append(result, &copied)
		}
	}
	return result, nil
}

func (store *memoryCredentials) Get(_ context.Context, id string) (*models.Credential, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	credential, ok := store.credentials[id]
	if !ok {
		return nil, errors.New("missing")
	}
	copied := *credential
	return &copied, nil
}

func (store *memoryCredentials) Create(_ context.Context, providerID, label string, data map[string]any, expiresAt *time.Time) (*models.Credential, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	id := randomID("c")[:10]
	credential := &models.Credential{ID: id, ProviderID: providerID, Label: label, Data: data, ExpiresAt: expiresAt, CreatedAt: time.Now()}
	store.credentials[id] = credential
	store.order = append(store.order, id)
	return credential, nil
}

func (store *memoryCredentials) UpdateData(_ context.Context, id string, data map[string]any, expiresAt *time.Time) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.credentials[id].Data, store.credentials[id].ExpiresAt = data, expiresAt
	return nil
}

func (store *memoryCredentials) UpdateLabel(_ context.Context, id, label string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.credentials[id].Label = label
	return nil
}

func (store *memoryCredentials) DisableByPlugin(_ context.Context, id, reason string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.credentials[id].Disabled, store.credentials[id].DisabledReason = true, reason
	return nil
}

func (store *memoryCredentials) EnableByPlugin(_ context.Context, id string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.credentials[id].Disabled = false
	return nil
}

func (store *memoryCredentials) Park(_ context.Context, id, scope string, ttl time.Duration, reason string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.parks[id] = append(store.parks[id], Park{Scope: scope, Reason: reason, Until: time.Now().Add(ttl)})
	return nil
}

func (store *memoryCredentials) Unpark(_ context.Context, id, scope string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	kept := store.parks[id][:0]
	for _, park := range store.parks[id] {
		if park.Scope != scope {
			kept = append(kept, park)
		}
	}
	store.parks[id] = kept
	return nil
}

func (store *memoryCredentials) Parks(_ context.Context, id string) ([]Park, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	return append([]Park{}, store.parks[id]...), nil
}

func (store *memoryCredentials) SetStatus(context.Context, string, *Status) error         { return nil }
func (store *memoryCredentials) Status(context.Context, string) (*Status, error)          { return nil, nil }
func (store *memoryCredentials) SetBilling(context.Context, string, string) error         { return nil }
func (store *memoryCredentials) SetMigratedVersion(context.Context, string, string) error { return nil }

// mockUpstream answers by the bearer key of each request.
type mockUpstream struct {
	mutex sync.Mutex
	calls []string
	reply func(request *http.Request) *http.Response
}

func (mock *mockUpstream) RoundTrip(request *http.Request) (*http.Response, error) {
	mock.mutex.Lock()
	mock.calls = append(mock.calls, request.Header.Get("Authorization"))
	mock.mutex.Unlock()
	response := mock.reply(request)
	response.Request = request
	return response, nil
}

func answer(status int, contentType, body string, headers map[string]string) *http.Response {
	header := http.Header{"Content-Type": []string{contentType}}
	for name, value := range headers {
		header.Set(name, value)
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

const kitPlugin = `
local plugin = require("plugin")
local openai = require("openai")

plugin.manifest {
  id = "test/kit",
  name = "Kit",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.kit.example" },
}

plugin.provider("kit", openai.provider {
  base_url = "https://api.kit.example/v1",
  models = { { name = "kit-1" } },
})
`

func TestAttemptRotatesARateLimitedKey(t *testing.T) {
	service := newService(nil)
	store := newMemoryCredentials(
		&models.Credential{ID: "a", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()},
		&models.Credential{ID: "b", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-two"}, CreatedAt: time.Now().Add(time.Second)},
	)
	service.SetCredentialStore(store)
	upstream := &mockUpstream{reply: func(request *http.Request) *http.Response {
		if strings.Contains(request.Header.Get("Authorization"), "key-number-one") {
			return answer(429, "application/json", `{"error":{"message":"slow down"}}`, map[string]string{"Retry-After": "30"})
		}
		return answer(200, "application/json", `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, nil)
	}}
	service.SetMockTransport(upstream)
	installTestRecord(t, service, kitPlugin)
	meta := HandlerMeta{TypeKey: "kit", ProviderID: "kit-provider", Model: models.ModelId("kit/kit-1"), ProviderConfig: map[string]any{}}
	response, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if response.Choices[0].Message.Content != "hello" {
		t.Fatalf("unexpected answer %+v", response.Choices[0].Message)
	}
	parks, _ := store.Parks(context.Background(), "a")
	if len(parks) != 1 || parks[0].Reason != "rate limited" {
		t.Fatalf("key a not parked: %+v", parks)
	}
	if len(upstream.calls) != 2 {
		t.Fatalf("expected two upstream calls, got %v", upstream.calls)
	}
	upstream.reply = func(request *http.Request) *http.Response {
		events := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"stre\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"am\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"
		return answer(200, "text/event-stream", events, nil)
	}
	var stream bytes.Buffer
	if err := service.CompleteStream(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Stream: true, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}, &stream); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if !strings.Contains(stream.String(), `"content":"stre"`) || !strings.Contains(stream.String(), `"finish_reason":"stop"`) {
		t.Fatalf("unexpected stream %q", stream.String())
	}
}

func TestCredentialBillingFollowsTheDeclaration(t *testing.T) {
	service := newService(nil)
	declared := `credentials = { require("ui").raw_json_form, billing = "subscription" },
  base_url = "https://api.kit.example/v1",`
	installTestRecord(t, service, strings.Replace(kitPlugin, `base_url = "https://api.kit.example/v1",`, declared, 1))
	for _, test := range []struct{ typeKey, stored, want string }{
		{"kit", "", BillingSubscription},
		{"kit", BillingFree, BillingFree},
		{"unknown", "", BillingMetered},
	} {
		if got := service.CredentialBilling(test.typeKey, &models.Credential{Billing: test.stored}); got != test.want {
			t.Errorf("billing of %q on %q: got %q, want %q", test.stored, test.typeKey, got, test.want)
		}
	}
}

const framedPlugin = `
local plugin = require("plugin")
local errors = require("errors")

plugin.manifest {
  id = "test/framed",
  name = "Framed",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.framed.example" },
}

plugin.provider("framed", {
  credentials = { require("ui").raw_json_form },
  models = { { name = "framed-1" } },
  chat = function(ctx, request, reply)
    ctx:attempt {
      send = function(try)
        return try.http:post("https://api.framed.example/chat", { bearer = try.credential.data.api_key, json = {} })
      end,
      read = function(response, try)
        local body = response:json()
        reply:text("partial ")
        if body.error then
          return try:cool("1m", { reason = "throttled in body", error = errors.rate_limit("throttled") })
        end
        reply:text(body.text)
      end,
    }
  end,
})
`

func TestAttemptReadVerdictFailsOver(t *testing.T) {
	service := newService(nil)
	store := newMemoryCredentials(
		&models.Credential{ID: "a", ProviderID: "framed-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()},
		&models.Credential{ID: "b", ProviderID: "framed-provider", Data: map[string]any{"api_key": "key-number-two"}, CreatedAt: time.Now().Add(time.Second)},
	)
	service.SetCredentialStore(store)
	upstream := &mockUpstream{reply: func(request *http.Request) *http.Response {
		if strings.Contains(request.Header.Get("Authorization"), "key-number-one") {
			return answer(200, "application/json", `{"error":"throttled"}`, nil)
		}
		return answer(200, "application/json", `{"text":"hello"}`, nil)
	}}
	service.SetMockTransport(upstream)
	installTestRecord(t, service, framedPlugin)
	meta := HandlerMeta{TypeKey: "framed", ProviderID: "framed-provider", Model: models.ModelId("framed/framed-1"), ProviderConfig: map[string]any{}}
	response, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	// The failed attempt's partial text is discarded, not joined.
	if response.Choices[0].Message.Content != "partial hello" {
		t.Fatalf("unexpected answer %+v", response.Choices[0].Message)
	}
	parks, _ := store.Parks(context.Background(), "a")
	if len(parks) != 1 || parks[0].Reason != "throttled in body" {
		t.Fatalf("key a not parked: %+v", parks)
	}
}

func TestAttemptRaisesQuotaWhenEveryKeyIsParked(t *testing.T) {
	service := newService(nil)
	store := newMemoryCredentials(&models.Credential{ID: "a", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()})
	service.SetCredentialStore(store)
	service.SetMockTransport(&mockUpstream{reply: func(*http.Request) *http.Response {
		return answer(429, "application/json", `{"error":{"message":"slow down"}}`, map[string]string{"Retry-After": "30"})
	}})
	installTestRecord(t, service, kitPlugin)
	meta := HandlerMeta{TypeKey: "kit", ProviderID: "kit-provider", Model: models.ModelId("kit/kit-1"), ProviderConfig: map[string]any{}}
	_, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	var pluginError *PluginError
	if !errors.As(err, &pluginError) || pluginError.Err.Code != "rate_limit" {
		t.Fatalf("expected rate_limit, got %v", err)
	}
	_, err = service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	if !errors.As(err, &pluginError) || pluginError.Err.Code != "rate_limit" || !pluginError.Err.HasRetryAfter {
		t.Fatalf("expected cooling rate_limit with retry_after, got %v", err)
	}
}
