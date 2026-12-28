package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const dashboardBudgetPlugin = `
local plugin = require("plugin")
plugin.manifest {
  id = "tester/budget",
  name = "Budget",
  version = "1.0.0",
  api = "3.0",
  hosts = { "docker.example" },
  docker = {
    images = { llama = "ghcr.io/example/llama:1@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "4GiB", cpu = 2, configurable = true },
    allocation = {
      llama = { memory = { minimum = "1GiB", share = "100%" }, cpu = { minimum = 1, share = "100%" } },
    },
  },
}
plugin.provider("budget", { chat = function(ctx, request, reply) reply:finish("stop") end })
`

func TestProviderDockerLimitsAndPluginPut(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	dockerService := dockerhost.New(database)
	luaService.SetDocker(dockerService)
	if _, err := luaService.InstallSQLite(context.Background(), []byte(dashboardBudgetPlugin), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	providers := provider.NewGorm(database)
	providers.SetLuaService(luaService)
	first, err := providers.Create(context.Background(), provider.CreateOptions{Name: "Budget", TypeKey: "budget"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	second, err := providers.Create(context.Background(), provider.CreateOptions{Name: "Budget 2", TypeKey: "budget", Qualifier: "two"})
	if err != nil {
		t.Fatalf("create second provider: %v", err)
	}

	h := &Handler{luaService: luaService, dockerService: dockerService, gormProviderService: providers}
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		h.Register(mux)
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}

	recorder := serve(http.MethodGet, "/api/llm-router/dashboard/providers/"+first.ID+"/docker", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("get docker: %d %s", recorder.Code, recorder.Body.String())
	}
	var view providerDockerView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Limits == nil || !view.Limits.Configurable || !view.Limits.Shared {
		t.Fatalf("limits = %+v", view.Limits)
	}

	recorder = serve(http.MethodPut, "/api/llm-router/dashboard/plugins/tester%2Fbudget/docker/limits", `{"cpu":2,"memory_bytes":4294967296}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("put without host capacity: %d %s", recorder.Code, recorder.Body.String())
	}

	recorder = serve(http.MethodGet, "/api/llm-router/dashboard/providers/"+second.ID+"/docker", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("second get: %d %s", recorder.Code, recorder.Body.String())
	}
	var secondView providerDockerView
	if err := json.Unmarshal(recorder.Body.Bytes(), &secondView); err != nil {
		t.Fatal(err)
	}
	if secondView.PluginID != view.PluginID || secondView.Limits == nil || secondView.Limits.Allocated != view.Limits.Allocated {
		t.Fatalf("providers do not share one budget: %+v vs %+v", view.Limits, secondView.Limits)
	}
}
