package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/statepool"
	lua "github.com/yuin/gopher-lua"
)

func TestHTTPClientMetatableDoesNotHijackOrPin(t *testing.T) {
	firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "first")
	}))
	defer firstServer.Close()
	secondServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "second")
	}))
	defer secondServer.Close()

	ctx := &executionContext{pluginID: "metatable-test"}
	first := newContainerHTTPClient(ctx, dockerhost.ContainerHTTP{Client: firstServer.Client(), BaseURL: firstServer.URL}, 5000)
	second := newContainerHTTPClient(ctx, dockerhost.ContainerHTTP{Client: secondServer.Client(), BaseURL: secondServer.URL}, 5000)

	L := newSandboxState(ctx)
	defer L.Close()
	L.SetGlobal("first_client", first.toLua(L))
	L.SetGlobal("second_client", second.toLua(L))

	if err := L.DoString(`
		local r1, err1 = first_client:request({ method = "GET", url = "/one" })
		if err1 ~= nil then error("first failed: " .. err1.message) end
		if r1.body ~= "first" then error("expected first, got " .. r1.body) end
		local r2, err2 = second_client:request({ method = "GET", url = "/two" })
		if err2 ~= nil then error("second failed: " .. err2.message) end
		if r2.body ~= "second" then error("expected second, got " .. r2.body) end
	`); err != nil {
		t.Fatalf("http client metatable hijack: %v", err)
	}
}

func TestPooledStateDoesNotLeakGlobalsOrBuiltins(t *testing.T) {
	statepool.InvalidateAll()
	service := setupService(t)
	source := `--- @plugin Leak Test
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("leak-type", {
  complete = function(ctx, request)
    if request.model == "leak-type/poison" then
      leaked_global = "secret-from-call-1"
      string.leaked_fn = function() return "poison" end
      math.leaked_value = 42
      json.leaked_json = true
      getmetatable("").__leaked = "meta"
      return {
        id = "1",
        object = "chat.completion",
        created = 1,
        model = "leak-type/poison",
        choices = { { index = 0, message = { role = "assistant", content = "poisoned" }, finish_reason = "stop" } },
      }, nil
    end
    local seen = {}
    if leaked_global ~= nil then table.insert(seen, "global") end
    if string.leaked_fn ~= nil then table.insert(seen, "string") end
    if math.leaked_value ~= nil then table.insert(seen, "math") end
    if json.leaked_json ~= nil then table.insert(seen, "json") end
    if getmetatable("").__leaked ~= nil then table.insert(seen, "string_meta") end
    return {
      id = "2",
      object = "chat.completion",
      created = 1,
      model = "leak-type/check",
      choices = { { index = 0, message = { role = "assistant", content = table.concat(seen, ",") }, finish_reason = "stop" } },
    }, nil
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := service.Complete(context.Background(), testMetadata("leak-type", "leak-type/poison", nil),
		&models.ChatCompletionRequest{Model: "leak-type/poison"}); err != nil {
		t.Fatalf("poison call: %v", err)
	}
	response, err := service.Complete(context.Background(), testMetadata("leak-type", "leak-type/check", nil),
		&models.ChatCompletionRequest{Model: "leak-type/check"})
	if err != nil {
		t.Fatalf("check call: %v", err)
	}
	if got := response.Choices[0].Message.Content; got != "" {
		t.Fatalf("pooled state leaked across calls: %v", got)
	}
}

func TestFromLuaValueRejectsCyclicTables(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	table := L.NewTable()
	table.RawSetString("self", table)
	if _, err := fromLuaValue(table); err == nil {
		t.Fatal("expected error for cyclic Lua table")
	}
}

func TestFromLuaValueRejectsExcessiveDepth(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	root := L.NewTable()
	current := root
	for i := 0; i < 200; i++ {
		next := L.NewTable()
		current.RawSetString("child", next)
		current = next
	}
	if _, err := fromLuaValue(root); err == nil {
		t.Fatal("expected error for deeply nested Lua table")
	}
}

func TestCredentialsParkRejectsInvalidTTL(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5, 0, 1e20} {
		called := false
		exec := &executionContext{
			pluginID:     "park-test",
			capabilities: capabilities{credentials: true},
			credentialPark: func(_ context.Context, _ string, _ time.Duration, _ string) error {
				called = true
				return nil
			},
		}
		L := newSandboxState(exec)
		L.SetGlobal("bad_ttl", lua.LNumber(value))
		err := L.DoString(`llm_router.credentials.park("c1", bad_ttl, "reason")`)
		L.Close()
		if err == nil {
			t.Errorf("park accepted invalid ttl %v", value)
		}
		if called {
			t.Errorf("park invoked backend for invalid ttl %v", value)
		}
	}
}

func TestStorageSetRejectsInvalidTTL(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5, 1e20} {
		called := false
		exec := &executionContext{
			pluginID: "storage-test",
			storage: &stubStorage{setFunc: func(string, string, string, any, time.Duration) error {
				called = true
				return nil
			}},
		}
		L := newSandboxState(exec)
		L.SetGlobal("bad_ttl", lua.LNumber(value))
		err := L.DoString(`llm_router.storage.set("scope", "key", "value", { ttl = bad_ttl })`)
		L.Close()
		if err == nil {
			t.Errorf("storage.set accepted invalid ttl %v", value)
		}
		if called {
			t.Errorf("storage.set invoked backend for invalid ttl %v", value)
		}
	}
}

type stubStorage struct {
	setFunc func(pluginID, scope, key string, value any, ttl time.Duration) error
}

func (s *stubStorage) set(pluginID, scope, key string, value any, ttl time.Duration) error {
	return s.setFunc(pluginID, scope, key, value, ttl)
}
func (s *stubStorage) get(string, string, string) (any, error) { return nil, nil }
func (s *stubStorage) delete(string, string, string) error     { return nil }

func TestCredentialsRejectCrossProviderAccess(t *testing.T) {
	other := &models.Credential{ID: "cred-b", ProviderID: "provider-b", Data: map[string]any{"api_key": "secret-b"}}
	updated, disabled, enabled, parked, unparked := false, false, false, false, false
	exec := &executionContext{
		pluginID:             "isolation-test",
		providerID:           "provider-a",
		allowCredentialWrite: true,
		capabilities:         capabilities{credentials: true},
		credentialGet: func(_ context.Context, id string) (*models.Credential, error) {
			if id == other.ID {
				return other, nil
			}
			return nil, nil
		},
		credentialUpdate:  func(_ context.Context, _ string, _ map[string]any) error { updated = true; return nil },
		credentialDisable: func(_ context.Context, _ string, _ string) error { disabled = true; return nil },
		credentialEnable:  func(_ context.Context, _ string) error { enabled = true; return nil },
		credentialPark:    func(_ context.Context, _ string, _ time.Duration, _ string) error { parked = true; return nil },
		credentialUnpark:  func(_ context.Context, _ string) error { unparked = true; return nil },
		credentialParked: func(_ context.Context, _ string) (*models.ParkEntry, error) {
			return &models.ParkEntry{Reason: "x"}, nil
		},
		automationOn: func(string) bool { return true },
	}
	L := newSandboxState(exec)
	defer L.Close()
	if err := L.DoString(`if llm_router.credentials.get("cred-b") ~= nil then error("leaked cross-provider credential") end`); err != nil {
		t.Fatalf("get leaked: %v", err)
	}
	for _, call := range []string{
		`llm_router.credentials.update("cred-b", { api_key = "x" })`,
		`llm_router.credentials.disable("cred-b", "x")`,
		`llm_router.credentials.enable("cred-b")`,
		`llm_router.credentials.park("cred-b", 60, "x")`,
		`llm_router.credentials.unpark("cred-b")`,
		`llm_router.credentials.parked("cred-b")`,
		`llm_router.credentials.stick("cred-b")`,
	} {
		if err := L.DoString(call); err == nil {
			t.Errorf("expected cross-provider rejection for %s", call)
		}
	}
	if updated || disabled || enabled || parked || unparked {
		t.Fatalf("cross-provider mutation happened: updated=%v disabled=%v enabled=%v parked=%v unparked=%v",
			updated, disabled, enabled, parked, unparked)
	}
}

func TestCredentialsFailClosedOnLookupError(t *testing.T) {
	disabled, parked, stuck := false, false, false
	exec := &executionContext{
		pluginID:             "lookup-error-test",
		providerID:           "provider-a",
		allowCredentialWrite: true,
		capabilities:         capabilities{credentials: true},
		credentialGet: func(_ context.Context, _ string) (*models.Credential, error) {
			return nil, errors.New("database offline")
		},
		credentialDisable: func(_ context.Context, _ string, _ string) error { disabled = true; return nil },
		credentialPark:    func(_ context.Context, _ string, _ time.Duration, _ string) error { parked = true; return nil },
		stickyCredentialSet: func(string, string, string) {
			stuck = true
		},
		automationOn: func(string) bool { return true },
	}
	L := newSandboxState(exec)
	defer L.Close()
	for _, call := range []string{
		`llm_router.credentials.disable("cred-a", "x")`,
		`llm_router.credentials.park("cred-a", 60, "x")`,
		`llm_router.credentials.stick("cred-a")`,
	} {
		if err := L.DoString(call); err == nil {
			t.Errorf("expected fail-closed error for %s when credentialGet fails", call)
		}
	}
	if disabled || parked || stuck {
		t.Fatalf("mutation occurred despite credentialGet error: disabled=%v parked=%v stuck=%v", disabled, parked, stuck)
	}
}

func TestSetDockerNilDoesNotPanic(t *testing.T) {
	service := setupService(t)
	service.SetDocker(nil)
}

func TestDeleteEvictsPluginCachesAndRecordCrashCompacts(t *testing.T) {
	service := setupService(t)
	source := `--- @plugin Evict Test
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("evict-type", {
  complete = function(ctx, request)
    return nil, { message = "no", code = "server_error" }
  end,
})
`
	record, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := service.Permissions(record); err != nil {
		t.Fatalf("permissions: %v", err)
	}
	for i := 0; i < 120; i++ {
		service.recordCrash(record.ID, "evict-type", fmt.Sprintf("crash-%d", i))
	}
	service.logMu.Lock()
	crashCap := cap(service.crashes[record.ID])
	crashLen := len(service.crashes[record.ID])
	service.logMu.Unlock()
	if crashLen != 50 || crashCap > 128 {
		t.Fatalf("recordCrash retained oversized backing array: len=%d cap=%d", crashLen, crashCap)
	}
	if _, ok := service.manifestCache.Load(record.ID); !ok {
		t.Fatal("expected manifestCache entry before delete")
	}
	if err := service.DeleteSQLite(context.Background(), record.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := service.manifestCache.Load(record.ID); ok {
		t.Fatal("manifestCache entry survived DeleteSQLite")
	}
	if len(service.Crashes(record.ID)) != 0 {
		t.Fatal("crashes survived DeleteSQLite")
	}
}

func TestParseLogKeysStopsAtLimit(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	table := L.NewTable()
	for i := 0; i < maxLogKeys+5; i++ {
		table.RawSetString(fmt.Sprintf("k%d", i), lua.LString(strings.Repeat("x", 10)))
	}
	fn := L.NewFunction(func(L *lua.LState) int {
		parseLogKeys("test", L, table)
		return 0
	})
	L.Push(fn)
	if err := L.PCall(0, 0, nil); err == nil {
		t.Fatal("expected error when exceeding maxLogKeys")
	}
}
