package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestPluginDockerLogsValidation(t *testing.T) {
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
	mux := http.NewServeMux()
	(&Handler{luaService: luaService, dockerService: dockerService}).Register(mux)

	cases := []struct {
		name  string
		query string
	}{
		{name: "tail too small", query: "target=llama&tail=0"},
		{name: "tail too large", query: "target=llama&tail=10001"},
		{name: "tail not numeric", query: "target=llama&tail=abc"},
		{name: "invalid since", query: "target=llama&since=not-a-time"},
		{name: "invalid until", query: "target=llama&until=not-a-time"},
		{name: "until before since", query: "target=llama&since=2026-12-29T23:05:00Z&until=2026-12-29T23:04:00Z"},
	}
	for _, testCase := range cases {
		request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugins/tester%2Fbudget/docker/logs?"+testCase.query, nil)
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d (%s), want 400", testCase.name, recorder.Code, recorder.Body.String())
		}
	}
}
