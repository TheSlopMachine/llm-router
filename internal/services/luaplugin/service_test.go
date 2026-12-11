package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const testPluginSource = `--- @plugin Test Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @description Test plugin
--- @allow_host example.com

llm_router.register("test-type", {
  complete = function(ctx, request)
    return {
      id = "chatcmpl-test",
      object = "chat.completion",
      created = 1700000000,
      model = request.model,
      choices = {
        { index = 0, message = { role = "assistant", content = "hello" }, finish_reason = "stop" },
      },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }
  end,

  validate_credentials = function(data)
    if data.api_key == nil or data.api_key == "" then
      return false, { message = "api_key required", code = "invalid_request_error" }
    end
    return true
  end,

  get_model_infos = function(ctx)
    return { { name = "model-a", display_name = "Model A" } }
  end,

  credential_schema = {
    { type = "input", name = "api_key", input_type = "password", label = "API Key", required = true },
    { type = "button", text = "Save", form_action = "submit" },
  },
})
`

func setupService(t *testing.T) *Service {
	t.Helper()
	service, err := New(testutil.SetupTestSQLite(t), nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	logger, handler := pluginLogger(service, slog.LevelDebug)
	service.SetLogger(logger)
	t.Cleanup(func() { handler.Drain(5 * time.Second) })
	return service
}

const iconPluginSource = `--- @plugin Icon Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @description Icon plugin
--- @allow_host example.com

llm_router.register("icon-type", {
  icon = "https://example.com/icon.svg",
  complete = function(ctx, request)
    return {
      id = "chatcmpl-icon",
      object = "chat.completion",
      created = 1700000000,
      model = request.model,
      choices = {
        { index = 0, message = { role = "assistant", content = "hi" }, finish_reason = "stop" },
      },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }
  end,
})
`

func TestInstallCapturesIcon(t *testing.T) {
	service := setupService(t)
	rec, err := service.InstallSQLite(context.Background(), []byte(iconPluginSource), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if got := rec.Icons["icon-type"]; got != "https://example.com/icon.svg" {
		t.Fatalf("record icon: got %q", got)
	}
	if got := service.Icon("icon-type"); got != "https://example.com/icon.svg" {
		t.Fatalf("registry icon: got %q", got)
	}
}

func TestInstallRejectsBadIcon(t *testing.T) {
	service := setupService(t)
	cases := map[string]string{
		"plain string":   `icon = "not a url"`,
		"wrong scheme":   `icon = "ftp://example.com/icon.svg"`,
		"http not https": `icon = "http://example.com/icon.svg"`,
		"non-string":     `icon = 42`,
		"oversized data": `icon = "data:image/svg+xml,` + strings.Repeat("a", 70<<10) + `"`,
		"data non-image": `icon = "data:text/plain,hello"`,
	}
	for name, iconLine := range cases {
		src := strings.Replace(iconPluginSource, `icon = "https://example.com/icon.svg",`, iconLine+",", 1)
		if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err == nil {
			t.Errorf("%s: expected install error", name)
		}
	}
}

func TestUpdateReplacesIcon(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(iconPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	v2 := strings.Replace(iconPluginSource, "@version 1.0.0", "@version 2.0.0", 1)
	v2 = strings.Replace(v2, `icon = "https://example.com/icon.svg",`, `icon = "https://example.com/icon2.svg",`, 1)
	if _, err := service.InstallSQLite(context.Background(), []byte(v2), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install v2: %v", err)
	}
	if got := service.Icon("icon-type"); got != "https://example.com/icon2.svg" {
		t.Fatalf("v2 icon: got %q", got)
	}
}

func TestParseManifest(t *testing.T) {
	m, err := ParseManifest([]byte(testPluginSource))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if m.Plugin != "Test Plugin" || m.Author != "tester" || m.Version != "1.0.0" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if len(m.AllowHosts) != 1 || m.AllowHosts[0] != "example.com" {
		t.Fatalf("allow hosts: %v", m.AllowHosts)
	}
	if m.Unsafe {
		t.Fatal("should not be unsafe")
	}
}

func TestParseManifestWildcard(t *testing.T) {
	src := "--- @plugin P\n--- @author a\n--- @version 1.0.0\n--- @plugin_api 2.0.0\n--- @allow_host *\n"
	m, err := ParseManifest([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !m.Unsafe {
		t.Fatal("wildcard must set unsafe")
	}
}

func TestParseManifestMissing(t *testing.T) {
	for _, src := range []string{
		"--- @plugin P\n--- @author a\n",
		"print('no header')\n",
		"--- @plugin P\n--- @author a\n--- @version 1.0.0\n--- @plugin_api 2.0.0\n",
	} {
		if _, err := ParseManifest([]byte(src)); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestCheckPluginAPI(t *testing.T) {
	originalAPI := PluginAPIVersion
	defer func() { PluginAPIVersion = originalAPI }()
	PluginAPIVersion = SemVer{Major: 2, Minor: 3, Patch: 2}

	// Patch: backward and forward compatible (lower, equal, higher patch on matching MAJOR.MINOR).
	for _, api := range []string{"2.3.0", "2.3.1", "2.3.2", "2.3.9", "v2.3", "2.3"} {
		if err := CheckPluginAPI(&Manifest{PluginAPI: api}); err != nil {
			t.Fatalf("API %s must pass patch compatibility: %v", api, err)
		}
	}
	// Minor: backward compatible (lower minor under matching major passes).
	for _, api := range []string{"2.0.0", "2.0", "v2.1.5", "2.2.99"} {
		if err := CheckPluginAPI(&Manifest{PluginAPI: api}); err != nil {
			t.Fatalf("API %s must pass minor backward compatibility: %v", api, err)
		}
	}
	// Newer minor under the served major reports too_new.
	newerMinor := fmt.Sprintf("%d.%d.0", PluginAPIVersion.Major, PluginAPIVersion.Minor+1)
	if err := CheckPluginAPI(&Manifest{PluginAPI: newerMinor}); err == nil {
		t.Fatalf("expected rejection of plugin API %s", newerMinor)
	} else {
		var compat *APICompatError
		if !errors.As(err, &compat) || compat.Reason != "too_new" {
			t.Fatalf("expected too_new, got: %v", err)
		}
	}
	// Newer major reports too_new.
	if err := CheckPluginAPI(&Manifest{PluginAPI: "3.0.0"}); err == nil {
		t.Fatal("expected rejection of newer plugin API")
	} else {
		var compat *APICompatError
		if !errors.As(err, &compat) || compat.Reason != "too_new" {
			t.Fatalf("expected too_new, got: %v", err)
		}
	}
	// Older major reports too_old (all 1.x plugins are cut off).
	for _, oldAPI := range []string{"0.7.0", "1.0", "1.12", "1.12.0"} {
		if err := CheckPluginAPI(&Manifest{PluginAPI: oldAPI}); err == nil {
			t.Fatalf("expected rejection of older plugin API %s", oldAPI)
		} else {
			var compat *APICompatError
			if !errors.As(err, &compat) || compat.Reason != "too_old" {
				t.Fatalf("expected too_old for %s, got: %v", oldAPI, err)
			}
		}
	}
	// Missing tag reports no_api_version.
	if err := CheckPluginAPI(&Manifest{}); err == nil {
		t.Fatal("expected rejection of missing plugin API")
	} else {
		var compat *APICompatError
		if !errors.As(err, &compat) || compat.Reason != "no_api_version" {
			t.Fatalf("expected no_api_version, got: %v", err)
		}
	}
}

func TestInstallAndComplete(t *testing.T) {
	service := setupService(t)
	rec, err := service.InstallSQLite(context.Background(), []byte(testPluginSource), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if rec.ID != "tester/Test-Plugin" {
		t.Fatalf("id: %q", rec.ID)
	}
	if len(rec.TypeKeys) != 1 || rec.TypeKeys[0] != "test-type" {
		t.Fatalf("type keys: %v", rec.TypeKeys)
	}
	if _, err := service.Lookup("test-type"); err != nil {
		t.Fatalf("lookup: %v", err)
	}

	response, err := service.Complete(context.Background(), testMetadata("test-type",
		&models.Credential{ID: "c1", Data: map[string]any{"api_key": "k"}}, "test-type/model-a", nil),
		&models.ChatCompletionRequest{Model: "test-type/model-a", Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(response.Choices) != 1 || response.Choices[0].Message.Content != "hello" {
		t.Fatalf("unexpected response: %+v", response)
	}
}

func TestValidateCredentials(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(testPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	ok, err := service.ValidateCredentials("test-type", map[string]any{"api_key": "secret"})
	if err != nil || !ok {
		t.Fatalf("valid creds rejected: ok=%v err=%v", ok, err)
	}
	ok, err = service.ValidateCredentials("test-type", map[string]any{})
	if err == nil || ok {
		t.Fatalf("invalid creds accepted: ok=%v err=%v", ok, err)
	}
}

func TestValidateCredentialsWithoutHandlerAccepts(t *testing.T) {
	service := setupService(t)
	source := `--- @plugin No Validator
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com
llm_router.register("no-validator", {
  complete = function(ctx, request) return nil, { message = "unused" } end,
  credential_schema = { { type = "secret", name = "api_key", label = "API Key" } },
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	ok, err := service.ValidateCredentials("no-validator", map[string]any{"api_key": "secret"})
	if err != nil || !ok {
		t.Fatalf("missing validate_credentials must accept: ok=%v err=%v", ok, err)
	}
}

func TestCredentialsEnabledBySignInFlowAlone(t *testing.T) {
	service := setupService(t)
	source := `--- @plugin Sign In Only
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com
llm_router.register("sign-in-only", {
  complete = function(ctx, request) return nil, { message = "unused" } end,
  auth_initiate = function(ctx) return { render = { { type = "input", name = "email", label = "Email" } } } end,
  auth_step = function(ctx, input) return { credentials = { email = input.values.email } } end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if !service.CredentialsEnabled("sign-in-only") {
		t.Fatal("a type with auth_initiate and no credential_schema must serve credentials")
	}
}

func TestSandboxDeniesUnsafeGlobals(t *testing.T) {
	service := setupService(t)
	bad := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

local x = os.execute("echo hi")
llm_router.register("bad", { complete = function() end })
`
	if _, err := service.InstallSQLite(context.Background(), []byte(bad), PluginOrigin{Manual: true}); err == nil {
		t.Fatal("expected install failure for os.execute access")
	} else if !strings.Contains(err.Error(), "non-function") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestErrorContract(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("err-type", {
  complete = function(ctx, request)
    return nil, { message = "slow down", code = "rate_limit", status = 429 }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("err-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	perr, ok := err.(*models.ProviderError)
	if !ok {
		t.Fatalf("expected ProviderError, got %T (%v)", err, err)
	}
	if perr.Code != "rate_limit" || perr.StatusCode != 429 || perr.Message != "slow down" {
		t.Fatalf("terminal: %+v", perr)
	}
}

func TestErrorContractDefaults(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("scope-type", {
  complete = function(ctx, request)
    return nil, { message = "out", code = "insufficient_quota", param = "model" }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("scope-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	perr, ok := err.(*models.ProviderError)
	if !ok {
		t.Fatalf("expected ProviderError, got %T (%v)", err, err)
	}
	if perr.Code != "insufficient_quota" || perr.Param != "model" || perr.StatusCode != 502 {
		t.Fatalf("defaults: %+v", perr)
	}
}

func TestErrorContractHeaders(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("hdr-type", {
  complete = function(ctx, request)
    return nil, { message = "slow down", code = "rate_limit", status = 429,
      headers = { ["retry-after"] = "3", ["x-drop"] = 7 } }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("hdr-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	perr, ok := err.(*models.ProviderError)
	if !ok {
		t.Fatalf("expected ProviderError, got %T (%v)", err, err)
	}
	if perr.Headers["retry-after"] != "3" {
		t.Fatalf("headers: %+v", perr.Headers)
	}
	if _, leaked := perr.Headers["x-drop"]; leaked {
		t.Fatalf("non-string header survived: %+v", perr.Headers)
	}
}

func TestErrorContractMissingMessageIsInternal(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("badscope-type", {
  complete = function(ctx, request)
    return nil, { code = "rate_limit" }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("badscope-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	var ierr *models.PluginInternalError
	if !errors.As(err, &ierr) {
		t.Fatalf("missing message must fail closed, got %T (%v)", err, err)
	}
}

func TestErrorContractPaymentRequired(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("pay-type", {
  complete = function(ctx, request)
    return nil, { message = "subscription required", code = "payment_required", status = 402 }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("pay-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	perr, ok := err.(*models.ProviderError)
	if !ok {
		t.Fatalf("expected ProviderError, got %T (%v)", err, err)
	}
	if perr.Code != "payment_required" || perr.StatusCode != 402 {
		t.Fatalf("payment: %+v", perr)
	}
}

func TestRuntimeCrashIsInternal(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("crash-type", {
  complete = function(ctx, request)
    local x = nil
    return x.field
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Complete(context.Background(), testMetadata("crash-type",
		&models.Credential{ID: "c1"}, "x/y", nil), &models.ChatCompletionRequest{Model: "x/y"})
	perr, ok := err.(*models.PluginInternalError)
	if !ok {
		t.Fatalf("expected PluginInternalError, got %T (%v)", err, err)
	}
	if perr.Cause == "" {
		t.Fatal("plugin crash must carry a cause")
	}
	if len(service.Crashes("a/P")) == 0 {
		t.Fatal("crash must be recorded")
	}
}

func TestLookupResolvesInstalled(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(testPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := service.Lookup("test-type"); err != nil {
		t.Fatalf("installed plugin must resolve: %v", err)
	}
}
