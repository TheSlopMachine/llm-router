package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigLiveAndMockModes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "alpha.lua"), []byte("llm_router.register(\"alpha-type\", {})\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "beta.lua"), []byte("-- comment\nllm_router.register('beta-type', {})\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("E2E_STORE_DIR", dir)
	t.Setenv("E2E_PLUGINS", "all")
	t.Setenv("E2E_TARGETS", "")
	t.Setenv("E2E_SCENARIOS", "all")
	t.Setenv("E2E_MODE", "mock")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.mode != modeMock || len(cfg.plugins) != 2 || cfg.plugins[0] != "alpha-type" || cfg.plugins[1] != "beta-type" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if !cfg.targets["media"] || !cfg.scenarios["rewind"] {
		t.Fatalf("mock mode should enable media and all scenarios: targets=%v scenarios=%v", cfg.targets, cfg.scenarios)
	}

	t.Setenv("E2E_MODE", "bogus")
	if _, err := loadConfig(); err == nil {
		t.Fatal("invalid E2E_MODE must fail")
	}
}

func TestDecodeWireErrorAcrossProtocols(t *testing.T) {
	openAI := decodeWireError(protocolOpenAI, httpResponse{
		status: 429,
		body:   []byte(`{"error":{"code":"quota_exceeded","type":"rate_limit_error","message":"limit"}}`),
	})
	if openAI.normalizedCode() != "quota_exceeded" {
		t.Fatalf("openai code = %q", openAI.normalizedCode())
	}

	anthropic := decodeWireError(protocolAnthropic, httpResponse{
		status:  429,
		headers: http.Header{"Retry-After": []string{"2"}},
		body:    []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`),
	})
	if anthropic.normalizedCode() != "rate_limit" || anthropic.retryAfter != 2*time.Second {
		t.Fatalf("anthropic decoded = %+v", anthropic)
	}

	google := decodeWireError(protocolGoogle, httpResponse{
		status: 503,
		body:   []byte(`{"error":{"code":503,"status":"UNAVAILABLE","message":"down"}}`),
	})
	if google.normalizedCode() != "model_unavailable" {
		t.Fatalf("google code = %q", google.normalizedCode())
	}
}

func TestModelPoolFallThroughAndExhaustion(t *testing.T) {
	r := &report{}
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "m1", Endpoints: []string{"chat/completions"}},
		{Name: "m2", Endpoints: []string{"chat/completions"}},
		{Name: "m3", Endpoints: []string{"chat/completions"}},
	}, r)

	tried := []string{}
	chosen := pool.run("t1", "chat/completions", func(model string) error {
		tried = append(tried, model)
		if model == "mock-1/m1" {
			return &wireError{status: 429, protocol: protocolOpenAI, code: "quota_exceeded"}
		}
		return nil
	})
	if chosen != "mock-1/m2" {
		t.Fatalf("chosen = %q, want mock-1/m2 (tried=%v)", chosen, tried)
	}
	if !pool.exhausted["mock-1/m1"] {
		t.Fatal("m1 should be marked exhausted after quota_exceeded")
	}

	// Next scenario should prefer proven m2 and never retry exhausted m1.
	tried2 := []string{}
	chosen2 := pool.run("t2", "chat/completions", func(model string) error {
		tried2 = append(tried2, model)
		return nil
	})
	if chosen2 != "mock-1/m2" || len(tried2) != 1 || tried2[0] != "mock-1/m2" {
		t.Fatalf("expected proven m2 first without m1, got chosen=%q tried=%v", chosen2, tried2)
	}
}

func TestCheckRunPluginEventsFailsOnInternalError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id":      42,
				"message": "Plugin internal failure",
				"keys": []map[string]any{
					{"key": "code", "value": "internal_error"},
					{"key": "error", "value": "lua panic"},
				},
			},
		})
	}))
	defer server.Close()

	err := checkRunPluginEvents(newHTTPClient(5*time.Second), server.URL, time.Now())
	if err == nil || !strings.Contains(err.Error(), "internal fault event 42") {
		t.Fatalf("expected internal fault error, got %v", err)
	}
}

func TestReportSkipReasonScopedByProvider(t *testing.T) {
	r := &report{}
	r.add("plugin-a", "-", "openai-chat", statusSkip, "quota_exceeded", 0)
	if _, ok := r.skipReason("plugin-b", "openai-chat"); ok {
		t.Fatal("skip reason must not leak across plugins")
	}
	if reason, ok := r.skipReason("plugin-a", "openai-chat"); !ok || reason != "quota_exceeded" {
		t.Fatalf("got reason=%q ok=%v", reason, ok)
	}
}
