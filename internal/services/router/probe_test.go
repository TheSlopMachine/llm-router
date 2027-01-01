package router

import (
	"context"
	"fmt"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

func modelProbeFixture(source string, withCheck bool) mockplugin.Fixture {
	handlers := []string{"chat"}
	if withCheck {
		handlers = append(handlers, "test_model")
	}
	return mockplugin.Fixture{
		PluginName: "Model Probe",
		TypeKey:    "model-probe-type",
		Models:     []string{"chat"},
		Handlers:   handlers,
		Source:     source,
	}
}

func modelProbeSource(checkBody string) string {
	registration := `  credentials = { ui.raw_json_form },
  models = { { name = "chat" } },
  chat = function(ctx, request, reply)
    error(errors.upstream("unused"))
  end,
`
	if checkBody != "" {
		registration += fmt.Sprintf(`  test_model = function(ctx, model)
%s
  end,
`, checkBody)
	}
	return `local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")

plugin.manifest { id = "tester/model-probe", name = "Model Probe", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("model-probe-type", {
` + registration + `})
`
}

func setupModelProbeRouter(t *testing.T, checkBody string) (*Service, string) {
	t.Helper()
	withCheck := checkBody != ""
	service, _, _, providerID := setupLuaRouter(t, modelProbeFixture(modelProbeSource(checkBody), withCheck))
	return service, providerID
}

func TestProbeModelHealthy(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "healthy", nil, "alive"`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if !result.OK || result.Response != "alive" {
		t.Fatalf("healthy must pass with response: %+v", result)
	}
	if result.QuotaExceeded {
		t.Fatalf("healthy must not set quota_exceeded: %+v", result)
	}
}

func TestProbeModelQuotaStaysTemporary(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "limited", "slow down"`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if result.OK {
		t.Fatalf("quota must fail: %+v", result)
	}
	if result.Code != "quota_exceeded" || !result.QuotaExceeded {
		t.Fatalf("quota must carry code and flag: %+v", result)
	}
}

func TestProbeModelUnhealthyMapsToUnavailable(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "unhealthy", "retired upstream"`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if result.OK {
		t.Fatalf("unhealthy must fail: %+v", result)
	}
	if result.Code != "model_unavailable" {
		t.Fatalf("unhealthy must map to model_unavailable: %+v", result)
	}
	if result.QuotaExceeded {
		t.Fatalf("unhealthy must not set quota_exceeded: %+v", result)
	}
}

func TestProbeModelUnknownKeeps(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "unknown", "try later"`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if result.OK || result.Code != "unknown" {
		t.Fatalf("unknown must fail with code: %+v", result)
	}
}

func TestProbeModelInvalidShapeFails(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "not-a-status"`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if result.OK || result.Code != "upstream_error" {
		t.Fatalf("invalid verdict must fail as upstream_error: %+v", result)
	}
}

func TestProbeModelUnsupported(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, "")
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if result.OK || result.Code != "unsupported" {
		t.Fatalf("handler-less type must report unsupported: %+v", result)
	}
}

func TestProbeModelEndpointPassthrough(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "healthy", nil, model.family .. ":" .. model.input`)
	cases := map[string]string{
		"": "chat:text", "chat": "chat:text", "vision": "chat:image", "speech": "speech:text",
		"transcription": "transcriptions:audio", "translation": "translations:audio",
		"image": "images:text", "images": "images:text",
		"video": "videos:text", "videos": "videos:text",
		"moderation": "moderations:text", "moderations": "moderations:text",
		"embeddings": "embeddings:text", "embedding": "embeddings:text",
	}
	for endpoint, want := range cases {
		result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), endpoint)
		if !result.OK || result.Response != want {
			t.Fatalf("endpoint %q: got %+v, want %q", endpoint, result, want)
		}
	}
}

func TestProbeModelInvalidID(t *testing.T) {
	service, _ := setupModelProbeRouter(t, `    return "healthy"`)
	result := service.TestModel(context.Background(), models.ModelId("not-a-model-id"), "chat")
	if result.OK {
		t.Fatalf("invalid id must fail: %+v", result)
	}
}

func TestProbeModelSkippedVerdict(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "skipped", "no probe for " .. model.family`)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/happywan"), "video")
	if result.OK || result.Code != "skipped" || !result.Skipped() || result.ModelUnavailable() || result.NonTerminalFailure() {
		t.Fatalf("skipped verdict mismatch: %+v", result)
	}
	if result.Summary != "health check skipped" || result.Error != "no probe for videos" {
		t.Fatalf("skipped details mismatch: %+v", result)
	}
}

func TestTestResultNonTerminalFailure(t *testing.T) {
	cases := []struct {
		name   string
		result TestResult
		want   bool
	}{
		{name: "healthy", result: TestResult{OK: true}, want: false},
		{name: "model_unavailable", result: TestResult{Code: "model_unavailable"}, want: false},
		{name: "unsupported", result: TestResult{Code: "unsupported"}, want: false},
		{name: "invalid_request", result: TestResult{Code: "invalid_request_error"}, want: false},
		{name: "provider_not_found", result: TestResult{Code: "provider_not_found"}, want: false},
		{name: "not_found", result: TestResult{Code: "not_found"}, want: false},
		{name: "inconclusive", result: TestResult{Code: "unknown", Summary: "health check inconclusive"}, want: true},
		{name: "quota_exceeded_code", result: TestResult{Code: "quota_exceeded", QuotaExceeded: true}, want: true},
		{name: "quota_flag_only", result: TestResult{Code: "custom_code", QuotaExceeded: true}, want: true},
		{name: "rate_limit", result: TestResult{Code: "rate_limit"}, want: true},
		{name: "upstream_error", result: TestResult{Code: "upstream_error"}, want: true},
		{name: "timeout", result: TestResult{Code: "timeout"}, want: true},
	}
	for _, tc := range cases {
		if got := tc.result.NonTerminalFailure(); got != tc.want {
			t.Errorf("%s: NonTerminalFailure() = %v, want %v (%+v)", tc.name, got, tc.want, tc.result)
		}
	}
}

type probeAccountingSpy struct {
	events []models.MetricEvent
}

func (spy *probeAccountingSpy) Record(_ context.Context, event models.MetricEvent, _ *models.ChatCompletionUsage) {
	spy.events = append(spy.events, event)
}

func TestProbeModelRecordsAccountingEventWithUsage(t *testing.T) {
	service, providerID := setupModelProbeRouter(t, `    return "healthy", nil, "OK", { input_tokens = 12, output_tokens = 3, cost = 0.0005 }`)
	spy := &probeAccountingSpy{}
	service.SetAccounting(spy)
	result := service.TestModel(context.Background(), models.ModelId(providerID+"/chat"), "chat")
	if !result.OK || result.Response != "OK" {
		t.Fatalf("healthy probe must succeed: %+v", result)
	}
	if len(spy.events) != 1 {
		t.Fatalf("expected 1 accounted probe event, got %d", len(spy.events))
	}
	got := spy.events[0]
	if got.TokenID != "probe" || got.StatusCode != 200 || got.ErrorType != "" || got.ProviderID != providerID {
		t.Fatalf("unexpected probe event: %+v", got)
	}
}
