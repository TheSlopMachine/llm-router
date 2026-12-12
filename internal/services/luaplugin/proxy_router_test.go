package luaplugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	lua "github.com/yuin/gopher-lua"
)

func TestLuaAutoProxyByAPIVersionAndRotate(t *testing.T) {
	ctx := context.Background()
	dbHandle := testutil.SetupTestSQLite(t)
	service, err := New(dbHandle, nil)
	if err != nil {
		t.Fatalf("new luaplugin: %v", err)
	}
	proxySvc, err := proxypool.New(dbHandle)
	if err != nil {
		t.Fatalf("new proxypool: %v", err)
	}
	service.SetProxyService(proxySvc)

	var p1Hits, p2Hits, explicitHits atomic.Int32
	proxy1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"via": "proxy1"})
	}))
	defer proxy1.Close()

	proxy2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"via": "proxy2"})
	}))
	defer proxy2.Close()

	explicitProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		explicitHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"via": "explicit"})
	}))
	defer explicitProxy.Close()

	if _, err := proxySvc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:   "pool-a",
		Name: "Pool A",
		Entries: []models.ProxyEntry{
			{URL: proxy1.URL, Country: "US"},
			{URL: proxy2.URL, Country: "US"},
		},
	}); err != nil {
		t.Fatalf("save pool-a: %v", err)
	}
	if _, err := proxySvc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "pool-explicit",
		Name:    "Pool Explicit",
		Entries: []models.ProxyEntry{{URL: explicitProxy.URL, Country: "US"}},
	}); err != nil {
		t.Fatalf("save pool-explicit: %v", err)
	}

	proxySvc.SetProviderProxyLookup(func(_ context.Context, providerID string) (models.ProviderProxyConfig, error) {
		if providerID == "prov-11" || providerID == "prov-10" {
			return models.ProviderProxyConfig{Pool: "pool-a", Countries: []string{"US"}}, nil
		}
		return models.ProviderProxyConfig{}, nil
	})

	// 1. @plugin_api 2.0.0 plugin without proxy_schema has ProxiesEnabled=true,
	// auto-routes via pool-a, supports rotate_proxy, and allows explicit proxy_url override.
	src20 := `--- @plugin Auto Proxy 2.0.0
--- @author test
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host api.example.com

llm_router.register("auto20", {
  complete = function(ctx, request)
    local client = llm_router.http_client({
      timeout_ms = 5000,
      proxy = { session = "s1", countries = { "US" }, fallback = "fail" },
    })
    local r1, err1 = client:request({ method = "POST", url = "http://api.example.com/v1/chat" })
    if err1 ~= nil then return nil, err1 end
    local rotated = client:rotate_proxy({ cooldown_seconds = 60 })
    local r2, err2 = client:request({ method = "POST", url = "http://api.example.com/v1/chat" })
    if err2 ~= nil then return nil, err2 end
    local r3, err3 = client:request({
      method = "POST",
      url = "http://api.example.com/v1/chat",
      proxy_url = ` + `"` + explicitProxy.URL + `"` + `,
    })
    if err3 ~= nil then return nil, err3 end
    local summary = json.decode(r1.body).via .. ":" .. tostring(rotated) .. ":" .. json.decode(r2.body).via .. ":" .. json.decode(r3.body).via
    return { choices = { { message = { role = "assistant", content = summary } } } }, nil
  end,
})
`
	if _, err := service.InstallSQLite(ctx, []byte(src20), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install 2.0.0: %v", err)
	}
	if !service.ProxiesEnabled("auto20") {
		t.Fatal("2.0.0 plugin must have ProxiesEnabled=true even without proxy_schema")
	}

	service.SetProxyAdmission(proxySvc.AdmitProxyURL)
	resp, err := service.Complete(ctx, HandlerMeta{ProviderID: "prov-11", TypeKey: "auto20"}, &models.ChatCompletionRequest{
		Model:    "prov-11/m",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("CompleteWithMeta 2.0.0: %v", err)
	}
	got := resp.Choices[0].Message.Content
	if (got != "proxy1:true:proxy2:explicit" && got != "proxy2:true:proxy1:explicit") || explicitHits.Load() != 1 {
		t.Fatalf("unexpected 2.0.0 route sequence %q (p1=%d p2=%d explicit=%d)", got, p1Hits.Load(), p2Hits.Load(), explicitHits.Load())
	}

	// 2. @plugin_api 1.10 plugin is rejected as too_old.
	src10 := `--- @plugin Legacy 1.10
--- @author test
--- @version 1.0.0
--- @plugin_api 1.10
--- @allow_host api.example.com

llm_router.register("legacy10", {
  complete = function(ctx, request)
    return { choices = { { message = { role = "assistant", content = "ok" } } } }, nil
  end,
})
`
	if _, err := service.InstallSQLite(ctx, []byte(src10), PluginOrigin{Manual: true}); err == nil {
		t.Fatal("expected @plugin_api 1.10 to be rejected")
	} else {
		var compat *APICompatError
		if !errors.As(err, &compat) || compat.Reason != "too_old" {
			t.Fatalf("expected too_old, got: %v", err)
		}
	}

	// 3. @plugin_api 2.0.0 plugin with proxy = false opts out of pool-a and stays direct.
	beforeHits := p1Hits.Load() + p2Hits.Load()
	srcOptOut := `--- @plugin Opt Out 2.0.0
--- @author test
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host api.example.com

llm_router.register("optout20", {
  complete = function(ctx, request)
    local client = llm_router.http_client({ timeout_ms = 1000, proxy = false })
    local _, call_err = client:request({ method = "GET", url = "http://api.example.com/v1" })
    return { choices = { { message = { role = "assistant", content = "direct:" .. tostring(call_err ~= nil) } } } }, nil
  end,
})
`
	if _, err := service.InstallSQLite(ctx, []byte(srcOptOut), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install optout 2.0.0: %v", err)
	}
	if _, err := service.Complete(ctx, HandlerMeta{ProviderID: "prov-10", TypeKey: "optout20"}, &models.ChatCompletionRequest{
		Model:    "prov-10/m",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatalf("Complete optout 2.0.0: %v", err)
	}
	if afterHits := p1Hits.Load() + p2Hits.Load(); afterHits != beforeHits {
		t.Fatalf("optout 2.0.0 plugin routed through pool-a unexpectedly: before=%d after=%d", beforeHits, afterHits)
	}
}

func TestLuaAutoProxyResetAndUnavailableStatus(t *testing.T) {
	ctx := context.Background()
	dbHandle := testutil.SetupTestSQLite(t)
	service, err := New(dbHandle, nil)
	if err != nil {
		t.Fatalf("new luaplugin: %v", err)
	}
	proxySvc, err := proxypool.New(dbHandle)
	if err != nil {
		t.Fatalf("new proxypool: %v", err)
	}
	service.SetProxyService(proxySvc)

	if _, err := proxySvc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "empty-us",
		Name:    "Empty US",
		Entries: []models.ProxyEntry{{URL: "http://127.0.0.1:9", Country: "DE"}},
	}); err != nil {
		t.Fatalf("save pool: %v", err)
	}
	proxySvc.SetProviderProxyLookup(func(_ context.Context, _ string) (models.ProviderProxyConfig, error) {
		return models.ProviderProxyConfig{Pool: "empty-us", Countries: []string{"US"}, Fallback: "fail"}, nil
	})

	src := `--- @plugin Proxy Reset Test
--- @author test
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host api.example.com

llm_router.register("reset11", {
  complete = function(ctx, request)
    local client = llm_router.http_client({ timeout_ms = 2000 })
    local _, err = client:request({ method = "GET", url = "http://api.example.com/v1" })
    local rotated = client:rotate_proxy()
    if err == nil then
      return nil, { message = "expected failure", code = "server_error", status = 500 }
    end
    return {
      choices = { {
        message = {
          role = "assistant",
          content = tostring(err.status) .. ":" .. tostring(err.reason) .. ":" .. tostring(rotated),
        },
      } },
    }, nil
  end,
})
`
	if _, err := service.InstallSQLite(ctx, []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	resp, err := service.Complete(ctx, HandlerMeta{ProviderID: "prov-reset", TypeKey: "reset11"}, &models.ChatCompletionRequest{
		Model:    "prov-reset/m",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got := resp.Choices[0].Message.Content; got != "503:no_proxy:false" {
		t.Fatalf("got %q, want 503:no_proxy:false", got)
	}
}

func TestDockerLifecycleDefaultProviderIDFallback(t *testing.T) {
	ctx := context.Background()
	dbHandle := testutil.SetupTestSQLite(t)
	service, err := New(dbHandle, nil)
	if err != nil {
		t.Fatalf("new luaplugin: %v", err)
	}
	src := `--- @plugin Docker Init Route Key
--- @author test
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host api.example.com
--- @require_api docker
--- @docker.image alpine:3.20
--- @docker.memory_limit_mb 64
--- @docker.cpu_limit 0.5

llm_router.register("docker-init", {
  initialize = function(ctx)
    local _, fault = llm_router.docker.status("app")
    if fault ~= nil and fault.reason ~= "unconfigured" then
      return fault
    end
    return true
  end,
  complete = function(ctx, request)
    return { choices = { { message = { role = "assistant", content = "ok" } } } }, nil
  end,
})
`
	rec, err := service.InstallSQLite(ctx, []byte(src), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := service.RunInitialize(ctx, rec, InitializeReasonStartup); err != nil {
		t.Fatalf("RunInitialize: %v", err)
	}
	policy, declared, err := service.dockerPolicy(rec)
	if err != nil || !declared {
		t.Fatalf("dockerPolicy: declared=%v err=%v", declared, err)
	}
	if policy.PluginID != rec.ID {
		t.Fatalf("unexpected pluginID %q", policy.PluginID)
	}
}

func TestAllowAutoPoolParseVersionAndRuntimeRejection(t *testing.T) {
	ctx := context.Background()
	dbHandle := testutil.SetupTestSQLite(t)
	service, err := New(dbHandle, nil)
	if err != nil {
		t.Fatalf("new luaplugin: %v", err)
	}
	proxySvc, err := proxypool.New(dbHandle)
	if err != nil {
		t.Fatalf("new proxypool: %v", err)
	}
	service.SetProxyService(proxySvc)
	service.SetProxyQuery(proxySvc.Query)
	service.SetProxyRequire(proxySvc.Require)
	service.SetProxyAdmission(proxySvc.AdmitProxyURL)

	// 1. parseProxyHints validates allow_auto_pool type.
	L := lua.NewState()
	defer L.Close()
	badTbl := L.NewTable()
	badTbl.RawSetString("allow_auto_pool", lua.LString("nope"))
	if _, err := parseProxyHints(badTbl, "t"); err == nil {
		t.Fatal("expected non-boolean allow_auto_pool to fail")
	}
	goodTbl := L.NewTable()
	goodTbl.RawSetString("allow_auto_pool", lua.LFalse)
	parsed, err := parseProxyHints(goodTbl, "t")
	if err != nil || parsed.AllowAutoPool == nil || *parsed.AllowAutoPool {
		t.Fatalf("parseProxyHints allow_auto_pool=false: %+v, err=%v", parsed, err)
	}

	// 2. @plugin_api 2.1.0 must reject proxy.allow_auto_pool.
	src21 := `--- @plugin Old API Auto Opt-Out
--- @author test
--- @version 1.0.0
--- @plugin_api 2.1.0
--- @allow_host api.example.com

llm_router.register("old21", {
  proxy = { allow_auto_pool = false },
  complete = function()
    return { choices = { { message = { role = "assistant", content = "ok" } } } }, nil
  end,
})
`
	if _, err := service.InstallSQLite(ctx, []byte(src21), PluginOrigin{Manual: true}); err == nil {
		t.Fatal("expected proxy.allow_auto_pool under @plugin_api 2.1.0 to fail install")
	}

	// 3. @plugin_api 2.2.0 persists ProxyHints and enforces at runtime.
	customProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"via": "custom"})
	}))
	defer customProxy.Close()

	if _, err := proxySvc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "custom-only",
		Name:    "Custom Only",
		Entries: []models.ProxyEntry{{URL: customProxy.URL, Country: "US"}},
	}); err != nil {
		t.Fatalf("save custom pool: %v", err)
	}

	proxySvc.SetProviderProxyLookup(func(_ context.Context, providerID string) (models.ProviderProxyConfig, error) {
		switch providerID {
		case "prov-auto":
			return models.ProviderProxyConfig{Pool: "auto", Fallback: "direct"}, nil
		case "prov-custom":
			return models.ProviderProxyConfig{Pool: "custom-only"}, nil
		default:
			return models.ProviderProxyConfig{}, nil
		}
	})

	src22 := `--- @plugin No Auto Pool
--- @author test
--- @version 1.0.0
--- @plugin_api 2.2.0
--- @allow_host api.example.com

llm_router.register("noauto22", {
  proxy_schema = {},
  proxy = { allow_auto_pool = false },
  complete = function(ctx, request)
    local q = llm_router.proxies.query({ pool = "auto" })
    local req_res, req_code = llm_router.proxies.require({ pool = "auto", fallback = "direct" })
    local client = llm_router.http_client({ timeout_ms = 2000 })
    local resp, call_err = client:request({ method = "POST", url = "http://api.example.com/v1/chat" })
    if call_err ~= nil then
      return {
        choices = { {
          message = {
            role = "assistant",
            content = tostring(#q) .. ":" .. tostring(req_res == nil) .. ":" .. tostring(req_code) .. ":" .. tostring(call_err.status) .. ":" .. tostring(call_err.reason) .. ":" .. tostring(call_err.retryable),
          },
        } },
      }, nil
    end
    return { choices = { { message = { role = "assistant", content = json.decode(resp.body).via } } } }, nil
  end,
})
`
	rec, err := service.InstallSQLite(ctx, []byte(src22), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install 2.2.0: %v", err)
	}
	loaded, err := service.GetSQLite(ctx, rec.ID)
	if err != nil {
		t.Fatalf("GetSQLite: %v", err)
	}
	if loaded.ProxyHints["noauto22"].AutoPoolAllowed() || service.ProxyHints("noauto22").AutoPoolAllowed() {
		t.Fatalf("expected persisted ProxyHints to disallow auto pool, got %+v", loaded.ProxyHints)
	}

	autoResp, err := service.Complete(ctx, HandlerMeta{ProviderID: "prov-auto", TypeKey: "noauto22"}, &models.ChatCompletionRequest{
		Model:    "prov-auto/m",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Complete prov-auto: %v", err)
	}
	if got := autoResp.Choices[0].Message.Content; got != "0:true:auto_pool_rejected:503:auto_pool_rejected:false" {
		t.Fatalf("prov-auto got %q, want 0:true:auto_pool_rejected:503:auto_pool_rejected:false", got)
	}

	customResp, err := service.Complete(ctx, HandlerMeta{ProviderID: "prov-custom", TypeKey: "noauto22"}, &models.ChatCompletionRequest{
		Model:    "prov-custom/m",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Complete prov-custom: %v", err)
	}
	if got := customResp.Choices[0].Message.Content; got != "custom" {
		t.Fatalf("prov-custom got %q, want custom", got)
	}
}
