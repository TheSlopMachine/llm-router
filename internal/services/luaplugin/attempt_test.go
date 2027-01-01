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
	order       []string
}

// memoryUsage is an in-memory UsageRecorder that keeps blocks and the
// durations they were asked for. Meters are not covered.
type memoryUsage struct {
	UsageRecorder
	mutex     sync.Mutex
	blocks    map[BlockScope]Closure
	durations map[BlockScope]time.Duration
	exhausted map[string]Closure
}

func newMemoryUsage() *memoryUsage {
	return &memoryUsage{blocks: map[BlockScope]Closure{}, durations: map[BlockScope]time.Duration{}, exhausted: map[string]Closure{}}
}

func (usage *memoryUsage) Block(scope BlockScope, reason, code string, duration time.Duration) time.Time {
	usage.mutex.Lock()
	defer usage.mutex.Unlock()
	usage.durations[scope] = duration
	until := time.Now().Add(max(duration, time.Minute))
	usage.blocks[scope] = Closure{Reason: reason, Code: code, Until: until}
	return until
}

func (usage *memoryUsage) Closed(_, credentialID, model, group string) *Closure {
	usage.mutex.Lock()
	defer usage.mutex.Unlock()
	if closure, ok := usage.exhausted[credentialID]; ok {
		return &closure
	}
	for scope, closure := range usage.blocks {
		if scope.CredentialID == credentialID && (scope.Model == "" || scope.Model == model) && (scope.Group == "" || scope.Group == group) {
			return &closure
		}
	}
	return nil
}

func newMemoryCredentials(credentials ...*models.Credential) *memoryCredentials {
	store := &memoryCredentials{credentials: map[string]*models.Credential{}}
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
	usage := newMemoryUsage()
	service.SetUsageRecorder(usage)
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
	scope := BlockScope{ProviderID: "kit-provider", CredentialID: "a"}
	if usage.blocks[scope].Reason != "rate limited" || usage.durations[scope] != 30*time.Second || len(usage.blocks) != 1 {
		t.Fatalf("key a must close for the time the upstream names: %+v %v", usage.blocks, usage.durations)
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
	usage := newMemoryUsage()
	service.SetUsageRecorder(usage)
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
	scope := BlockScope{ProviderID: "framed-provider", CredentialID: "a"}
	if usage.blocks[scope].Reason != "throttled in body" || usage.durations[scope] != time.Minute {
		t.Fatalf("key a must close: %+v %v", usage.blocks, usage.durations)
	}
}

const coolingPlugin = `
local plugin = require("plugin")

plugin.manifest { id = "test/cooling", name = "Cooling", version = "1.0.0", api = "3.0", hosts = { "api.cooling.example" } }

plugin.provider("cooling", {
  credentials = { require("ui").raw_json_form },
  models = { { name = "cooling-1" } },
  chat = function(ctx, request, reply)
    if request.messages[1].content == "loop" then
      for _, credential in ipairs(ctx.credentials:usable { group = "family" }) do
        credential:cool(nil, { group = "family", reason = "busy" })
      end
      return reply:text("done")
    end
    ctx:attempt {
      cooldown = "model",
      policy = { ["4xx"] = function(response, try)
        if response.status == 402 then return try:cool(nil, { reason = "arrears", scope = "credential" }) end
        return try:cool(nil, { reason = "no access" })
      end },
      send = function(try) return try.http:get("https://api.cooling.example/chat") end,
    }
  end,
})
`

func TestCoolClosesWhatItsScopeNames(t *testing.T) {
	for _, test := range []struct {
		name, content string
		status        int
		scope         BlockScope
		reason        string
	}{
		{"the model of the attempt", "hi", 403, BlockScope{ProviderID: "cooling-provider", CredentialID: "a", Model: "cooling-1"}, "no access"},
		{"the whole key on request", "hi", 402, BlockScope{ProviderID: "cooling-provider", CredentialID: "a"}, "arrears"},
		{"a group outside an attempt", "loop", 200, BlockScope{ProviderID: "cooling-provider", CredentialID: "a", Group: "family"}, "busy"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := newService(nil)
			service.SetCredentialStore(newMemoryCredentials(&models.Credential{ID: "a", ProviderID: "cooling-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()}))
			usage := newMemoryUsage()
			service.SetUsageRecorder(usage)
			service.SetMockTransport(&mockUpstream{reply: func(*http.Request) *http.Response { return answer(test.status, "application/json", `{}`, nil) }})
			installTestRecord(t, service, coolingPlugin)
			meta := HandlerMeta{TypeKey: "cooling", ProviderID: "cooling-provider", Model: models.ModelId("cooling/cooling-1"), ProviderConfig: map[string]any{}}
			_, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: test.content}}})
			if (err == nil) != (test.content == "loop") {
				t.Fatalf("complete: %v", err)
			}
			// No duration reaches the recorder as zero: it picks the pause.
			if duration, ok := usage.durations[test.scope]; len(usage.blocks) != 1 || usage.blocks[test.scope].Reason != test.reason || !ok || duration != 0 {
				t.Fatalf("blocks = %+v, durations = %v", usage.blocks, usage.durations)
			}
		})
	}
}

func TestExhaustedKeysRaiseQuotaAndMixedOnesRateLimit(t *testing.T) {
	service := newService(nil)
	service.SetCredentialStore(newMemoryCredentials(
		&models.Credential{ID: "a", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()},
		&models.Credential{ID: "b", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-two"}, CreatedAt: time.Now()},
	))
	usage := newMemoryUsage()
	service.SetUsageRecorder(usage)
	service.SetMockTransport(&mockUpstream{reply: func(*http.Request) *http.Response { t.Error("a closed key was used"); return answer(500, "", "", nil) }})
	installTestRecord(t, service, kitPlugin)
	meta := HandlerMeta{TypeKey: "kit", ProviderID: "kit-provider", Model: models.ModelId("kit/kit-1"), ProviderConfig: map[string]any{}}
	usage.exhausted["a"] = Closure{Meter: "daily", Reason: "Daily requests", Until: time.Now().Add(time.Hour)}
	usage.exhausted["b"] = Closure{Meter: "daily", Reason: "Daily requests", Until: time.Now().Add(2 * time.Hour)}
	for _, code := range []string{"insufficient_quota", "rate_limit"} {
		_, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
		var pluginError *PluginError
		if !errors.As(err, &pluginError) || string(pluginError.Err.Code) != code || !pluginError.Err.HasRetryAfter {
			t.Fatalf("error = %v, want %s", err, code)
		}
		if code == "insufficient_quota" && !strings.Contains(pluginError.Err.Message, "Daily requests") {
			t.Fatalf("the message must name the meter: %q", pluginError.Err.Message)
		}
		delete(usage.exhausted, "b")
		usage.Block(BlockScope{ProviderID: "kit-provider", CredentialID: "b"}, "rate limited", "rate_limit", time.Minute)
	}
}

func TestAttemptRaisesRateLimitWhenEveryKeyIsClosed(t *testing.T) {
	service := newService(nil)
	store := newMemoryCredentials(&models.Credential{ID: "a", ProviderID: "kit-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()})
	service.SetCredentialStore(store)
	service.SetUsageRecorder(newMemoryUsage())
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

func TestTryCoolSupportsGroupAndModelOverrides(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
local attempt = require("attempt")
local errors = require("errors")
plugin.manifest { id = "acme/scoped-cool", name = "Scoped", version = "1.0.0", api = "3.0", hosts = { "api.scoped.example" } }
plugin.provider("scoped", {
  credentials = { ui.raw_json_form },
  models = { { name = "m-free", meter_group = "free" }, { name = "m-paid", meter_group = "paid" } },
  chat = function(ctx, request, reply)
    ctx:attempt {
      policy = attempt.policy {
        [429] = function(_, try) return try:cool("30s", { group = "free", reason = "free rpm", error = errors.rate_limit("slow") }) end,
        [403] = function(_, try) return try:cool("45s", { scope = "model", reason = "model block", error = errors.permission("blocked") }) end,
      },
      send = function(try) return try.http:post("https://api.scoped.example/v1/chat", { json = {} }) end,
    }
  end,
})
`
	for _, tc := range []struct {
		name   string
		status int
		want   BlockScope
		reason string
	}{
		{"explicit group", 429, BlockScope{ProviderID: "scoped-provider", CredentialID: "a", Group: "free"}, "free rpm"},
		{"request model scope", 403, BlockScope{ProviderID: "scoped-provider", CredentialID: "a", Model: "m-free"}, "model block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newService(nil)
			service.SetCredentialStore(newMemoryCredentials(&models.Credential{ID: "a", ProviderID: "scoped-provider", Data: map[string]any{"api_key": "key-number-one"}, CreatedAt: time.Now()}))
			usage := newMemoryUsage()
			service.SetUsageRecorder(usage)
			service.SetMockTransport(&mockUpstream{reply: func(*http.Request) *http.Response { return answer(tc.status, "application/json", `{}`, nil) }})
			installTestRecord(t, service, source)
			meta := HandlerMeta{TypeKey: "scoped", ProviderID: "scoped-provider", Model: models.ModelId("scoped/m-free"), ProviderConfig: map[string]any{}}
			_, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
			if err == nil {
				t.Fatal("expected error")
			}
			if block, ok := usage.blocks[tc.want]; !ok || block.Reason != tc.reason {
				t.Fatalf("blocks = %+v, want %+v (%q)", usage.blocks, tc.want, tc.reason)
			}
		})
	}
}

func TestExhaustionErrorPreservesPermanentAndMixedCodes(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
plugin.manifest { id = "acme/exh", name = "Exhaust", version = "1.0.0", api = "3.0", hosts = { "api.exh.example" } }
plugin.provider("exh", {
  credentials = { ui.raw_json_form },
  models = { { name = "m1" } },
  chat = function(ctx, request, reply)
    ctx:attempt {
      cooldown = "model",
      send = function(try) return try.http:post("https://api.exh.example/v1/chat", { json = {} }) end,
    }
  end,
})
`
	meta := HandlerMeta{TypeKey: "exh", ProviderID: "exh-provider", Model: models.ModelId("exh/m1"), ProviderConfig: map[string]any{}}
	chatRequest := &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}

	t.Run("all model_not_found returns model_not_found without retry_after", func(t *testing.T) {
		service := newService(nil)
		service.SetCredentialStore(newMemoryCredentials(
			&models.Credential{ID: "a", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-a"}, CreatedAt: time.Now()},
			&models.Credential{ID: "b", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-b"}, CreatedAt: time.Now()},
		))
		usage := newMemoryUsage()
		usage.Block(BlockScope{ProviderID: "exh-provider", CredentialID: "a", Model: "m1"}, "model no longer available", "model_not_found", time.Minute)
		usage.Block(BlockScope{ProviderID: "exh-provider", CredentialID: "b", Model: "m1"}, "model no longer available", "model_not_found", 2*time.Minute)
		service.SetUsageRecorder(usage)
		installTestRecord(t, service, source)

		_, err := service.Complete(context.Background(), meta, chatRequest)
		var pluginError *PluginError
		if !errors.As(err, &pluginError) || pluginError.Err.Code != "model_not_found" || pluginError.Err.Message != "model no longer available" || pluginError.Err.HasRetryAfter {
			t.Fatalf("error = %+v, want model_not_found without retry_after", err)
		}
	})

	t.Run("mixed model_not_found and rate_limit returns rate_limit with retry_after", func(t *testing.T) {
		service := newService(nil)
		service.SetCredentialStore(newMemoryCredentials(
			&models.Credential{ID: "a", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-a"}, CreatedAt: time.Now()},
			&models.Credential{ID: "b", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-b"}, CreatedAt: time.Now()},
		))
		usage := newMemoryUsage()
		usage.Block(BlockScope{ProviderID: "exh-provider", CredentialID: "a", Model: "m1"}, "model no longer available", "model_not_found", time.Minute)
		usage.Block(BlockScope{ProviderID: "exh-provider", CredentialID: "b", Model: "m1"}, "rate limited", "rate_limit", 30*time.Second)
		service.SetUsageRecorder(usage)
		installTestRecord(t, service, source)

		_, err := service.Complete(context.Background(), meta, chatRequest)
		var pluginError *PluginError
		if !errors.As(err, &pluginError) || pluginError.Err.Code != "rate_limit" || !pluginError.Err.HasRetryAfter {
			t.Fatalf("error = %+v, want rate_limit with retry_after", err)
		}
	})

	t.Run("models_per_credential skips credentials that do not list model", func(t *testing.T) {
		perCredSource := strings.Replace(source, "models = { { name = \"m1\" } },", "models_per_credential = true,\n  models = function() return { { name = \"m1\" } } end,", 1)
		service := newService(nil)
		service.SetCredentialStore(newMemoryCredentials(
			&models.Credential{ID: "a", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-a"}, CreatedAt: time.Now()},
			&models.Credential{ID: "b", ProviderID: "exh-provider", Data: map[string]any{"api_key": "key-b"}, CreatedAt: time.Now()},
		))
		service.catalogs.set("exh-provider", providerCatalog{credentials: map[string][]string{"m1": {"a"}}})
		usage := newMemoryUsage()
		usage.Block(BlockScope{ProviderID: "exh-provider", CredentialID: "a", Model: "m1"}, "model no longer available", "model_not_found", time.Minute)
		service.SetUsageRecorder(usage)
		installTestRecord(t, service, perCredSource)

		_, err := service.Complete(context.Background(), meta, chatRequest)
		var pluginError *PluginError
		if !errors.As(err, &pluginError) || pluginError.Err.Code != "model_not_found" {
			t.Fatalf("error = %+v, want model_not_found", err)
		}
	})
}

func TestSingleCredentialProbeBypassesBlocksAndRejectSetsCode(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "acme/probe-cred", name = "ProbeCred", version = "1.0.0", api = "3.0", hosts = { "api.probe.example" } }
plugin.provider("probe", {
  credentials = { ui.raw_json_form },
  models = { { name = "m1" } },
  chat = function() end,
  test_credential = function(ctx, credential)
    if credential.data.state == "limited" then return "limited", "slow down", "10s" end
    return "unhealthy", "dead key"
  end,
  test_model = function(ctx, model)
    local usable = ctx.credentials:usable { model = model.name }
    if #usable == 1 and usable[1].id == "a" then
      return "healthy", nil, "ok"
    end
    return "unknown", "no credential"
  end,
})
`
	service := newService(nil)
	credA := &models.Credential{ID: "a", ProviderID: "probe-provider", Data: map[string]any{"state": "limited"}, CreatedAt: time.Now()}
	credB := &models.Credential{ID: "b", ProviderID: "probe-provider", Data: map[string]any{"state": "dead"}, CreatedAt: time.Now()}
	service.SetCredentialStore(newMemoryCredentials(credA, credB))
	usage := newMemoryUsage()
	usage.Block(BlockScope{ProviderID: "probe-provider", CredentialID: "a", Model: "m1"}, "gone", "model_not_found", time.Hour)
	service.SetUsageRecorder(usage)
	installTestRecord(t, service, source)

	modelResult, err := service.TestModel(context.Background(), HandlerMeta{
		ProviderID: "probe-provider", TypeKey: "probe", Model: "probe/m1", AllowedCredentials: []string{"a"},
	}, "chat", "text")
	if err != nil || modelResult.Status != TestHealthy {
		t.Fatalf("single-credential probe = %+v, err = %v", modelResult, err)
	}
	if _, err := service.TestCredential(context.Background(), "probe-provider", "probe", credA); err != nil {
		t.Fatalf("test_credential limited: %v", err)
	}
	if block := usage.blocks[BlockScope{ProviderID: "probe-provider", CredentialID: "a"}]; block.Code != "rate_limit" {
		t.Fatalf("limited block = %+v, want code rate_limit", block)
	}
	if _, err := service.TestCredential(context.Background(), "probe-provider", "probe", credB); err != nil {
		t.Fatalf("test_credential unhealthy: %v", err)
	}
	if block := usage.blocks[BlockScope{ProviderID: "probe-provider", CredentialID: "b"}]; block.Code != "authentication_error" {
		t.Fatalf("rejected block = %+v, want code authentication_error", block)
	}
}
