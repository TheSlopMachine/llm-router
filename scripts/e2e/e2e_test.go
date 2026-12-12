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
	t.Setenv("E2E_MODE", "")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.mode != modeMock || len(cfg.plugins) != 2 || cfg.plugins[0] != "alpha-type" || cfg.plugins[1] != "beta-type" {
		t.Fatalf("unset E2E_MODE should default to mock: %+v", cfg)
	}
	if !cfg.targets["media"] || !cfg.scenarios["rewind"] {
		t.Fatalf("mock mode should enable media and all scenarios: targets=%v scenarios=%v", cfg.targets, cfg.scenarios)
	}

	t.Setenv("E2E_MODE", "live")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatalf("loadConfig live: %v", err)
	}
	if cfg.mode != modeLive || cfg.store != dir {
		t.Fatalf("unexpected live config: %+v", cfg)
	}
	if cfg.targets["media"] || !cfg.targets["dialogue"] {
		t.Fatalf("live mode should use the default live targets: %v", cfg.targets)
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
	}, r, newHTTPClient(time.Second), time.Minute)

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

func TestAnthropicContentSkipsThinking(t *testing.T) {
	var out struct {
		Content anthropicContent `json:"content"`
	}
	if err := json.Unmarshal([]byte(`{"content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"pong"}]}`), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := out.Content.text(); got != "pong" {
		t.Fatalf("text = %q, want pong", got)
	}
}

func TestVisionCandidatesTakeImages(t *testing.T) {
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "text-only", Endpoints: []string{"chat/completions"}, InputModalities: []string{"text"}},
		{Name: "sees", Endpoints: []string{"chat/completions"}, InputModalities: []string{"image", "text"}},
	}, &report{}, newHTTPClient(time.Second), time.Minute)
	if got := pool.candidatesFor("vision"); len(got) != 1 || got[0] != "mock-1/sees" {
		t.Fatalf("vision candidates = %v, want only the model that takes images", got)
	}
	textOnly := newModelPool("mock", "mock-1", []modelView{
		{Name: "text-only", Endpoints: []string{"chat/completions"}, InputModalities: []string{"text"}},
	}, &report{}, newHTTPClient(time.Second), time.Minute)
	if got := textOnly.candidatesFor("vision"); len(got) != 0 {
		t.Fatalf("vision candidates = %v, want none for a text-only provider", got)
	}
}

func TestChatLimitsShapeCandidates(t *testing.T) {
	noStreaming := false
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "chat"},
		{Name: "unary-only", Streaming: &noStreaming},
		{Name: "classifier", Streaming: &noStreaming, MaxMessages: 1},
	}, &report{}, newHTTPClient(time.Second), time.Minute)
	if got := pool.candidatesFor("chat/completions"); len(got) != 2 || got[0] != "mock-1/chat" || got[1] != "mock-1/unary-only" {
		t.Fatalf("chat candidates = %v, want every model without a message cap", got)
	}
	if got := pool.candidatesFor("capped chat"); len(got) != 1 || got[0] != "mock-1/classifier" || pool.messageCap(got[0]) != 1 {
		t.Fatalf("capped chat candidates = %v", got)
	}
	if got := pool.candidatesFor("non-streaming chat"); len(got) != 2 {
		t.Fatalf("non-streaming chat candidates = %v, want both non-streaming models", got)
	}
	var tried []string
	pool.execute("stream", "chat/completions", statusPass, true, func(model string) error {
		tried = append(tried, model)
		return nil
	})
	if len(tried) != 1 || tried[0] != "mock-1/chat" {
		t.Fatalf("stream check tried %v, want only the streaming model", tried)
	}
}

func TestModelPoolBudgetEndsSlowScenario(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer server.Close()
	r := &report{}
	client := newHTTPClient(time.Minute).scoped()
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "m1", Endpoints: []string{"chat/completions"}},
		{Name: "m2", Endpoints: []string{"chat/completions"}},
	}, r, client, 200*time.Millisecond)
	started := time.Now()
	pool.run("slow", "chat/completions", func(string) error {
		_, err := client.do(http.MethodGet, server.URL, nil, nil)
		return err
	})
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("the scenario ran %s, past its 200ms budget", elapsed)
	}
	if len(r.results) != 1 || r.results[0].status != statusFail || !strings.Contains(r.results[0].reason, "timed out") {
		t.Fatalf("results = %+v, want one timed out failure", r.results)
	}
	if !client.deadline.IsZero() {
		t.Fatal("the budget outlives its scenario")
	}
}

func TestTimedOutModelSkipsLaterChecks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	r := &report{}
	client := newHTTPClient(time.Minute).scoped()
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "slow", Endpoints: []string{"chat/completions"}},
	}, r, client, 100*time.Millisecond)
	calls := 0
	check := func(string) error {
		calls++
		_, err := client.do(http.MethodGet, server.URL, nil, nil)
		return err
	}
	pool.run("first", "chat/completions", check)
	pool.run("second", "chat/completions", check)
	if calls != 1 {
		t.Fatalf("the timed out model ran %d checks, want 1", calls)
	}
	if len(r.results) != 2 || r.results[0].status != statusFail || r.results[1].status != statusSkip || !strings.Contains(r.results[1].reason, "timed out in an earlier check") {
		t.Fatalf("results = %+v, want a timeout then a skip", r.results)
	}
}

func TestListModelsStartsAtTheBottom(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"best"},{"name":"middle"},{"name":"cheapest"}]`))
	}))
	defer server.Close()
	views, err := listModels(newHTTPClient(time.Second), configuration{adminURL: server.URL}, "mock-1")
	if err != nil {
		t.Fatalf("listModels: %v", err)
	}
	if len(views) != 3 || views[0].Name != "cheapest" || views[2].Name != "best" {
		t.Fatalf("order = %+v, want the bottom of the list first", views)
	}
	pool := newModelPool("mock", "mock-1", views, &report{}, newHTTPClient(time.Second), time.Minute)
	if got := pool.candidatesFor("chat/completions"); got[0] != "mock-1/cheapest" {
		t.Fatalf("first candidate = %q, want the bottom model", got[0])
	}
}

func TestProviderStopsAfterTwoTimeouts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	r := &report{}
	client := newHTTPClient(time.Minute).scoped()
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "a", Endpoints: []string{"chat/completions"}},
		{Name: "b", Endpoints: []string{"chat/completions"}},
		{Name: "c", Endpoints: []string{"chat/completions"}},
	}, r, client, 100*time.Millisecond)
	calls := 0
	check := func(string) error {
		calls++
		_, err := client.do(http.MethodGet, server.URL, nil, nil)
		return err
	}
	for _, target := range []string{"first", "second", "third", "fourth"} {
		pool.run(target, "chat/completions", check)
	}
	if calls != 2 {
		t.Fatalf("the provider ran %d hanging checks, want 2", calls)
	}
	last := r.results[len(r.results)-1]
	if last.status != statusSkip || !strings.Contains(last.reason, "provider stopped after 2 timed out checks") {
		t.Fatalf("last result = %+v, want the provider stopped", last)
	}
}

func TestToolChecksNeedToolModels(t *testing.T) {
	r := &report{}
	pool := newModelPool("mock", "mock-1", []modelView{
		{Name: "plain", Endpoints: []string{"chat/completions"}},
	}, r, newHTTPClient(time.Second), time.Minute)
	ran := false
	pool.run("dialogue-multi-turn-openai", "tools", func(string) error {
		ran = true
		return nil
	})
	if ran || len(r.results) != 1 || r.results[0].status != statusSkip {
		t.Fatalf("ran=%v results=%+v, want a skip without a request", ran, r.results)
	}
}

func TestClassifySkipsRetryAfterPastDeadline(t *testing.T) {
	calls := 0
	reason, err := classify(time.Now().Add(time.Second), func() error {
		calls++
		return &wireError{status: 429, protocol: protocolOpenAI, code: "rate_limit", retryAfter: time.Minute}
	})
	if err != nil || reason != "rate_limit" || calls != 1 {
		t.Fatalf("reason=%q err=%v calls=%d, want a skip without waiting", reason, err, calls)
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
