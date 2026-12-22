package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/services/performance"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/services/ranking"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// TestRegisterBuildsMux guards route pattern registration: net/http panics
// on invalid patterns (e.g. a mid-pattern {...} wildcard), which would take
// the whole server down at startup. Every route must register cleanly.
func TestRegisterBuildsMux(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	h := &Handler{}
	mux := http.NewServeMux()
	h.Register(mux)

	service, err := proxypool.New(database)
	if err != nil {
		t.Fatalf("new proxy service: %v", err)
	}
	h.proxyService = service
	mux = http.NewServeMux()
	h.Register(mux)
	request := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/proxy/recheck-banned", strings.NewReader(`{"reason":"bad_status"}`))
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("recheck route: got %d (%s)", recorder.Code, recorder.Body.String())
	}
}

// TestPluginFileRoutes guards the upload review: a preview reports the
// permissions, and an install with another approved digest is refused.
func TestPluginFileRoutes(t *testing.T) {
	luaService, err := luaplugin.New(testutil.SetupTestSQLite(t), nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	mux := http.NewServeMux()
	(&Handler{luaService: luaService}).Register(mux)
	serve := func(path string) *httptest.ResponseRecorder {
		source := testPluginSource("tester/upload", "Upload", "1.0.0", "upload-type", []string{"example.com"}, "")
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(source))
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	recorder := serve("/api/llm-router/dashboard/plugins/preview-file")
	var preview pluginPreview
	if err := json.Unmarshal(recorder.Body.Bytes(), &preview); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("preview: got %d %s", recorder.Code, recorder.Body.String())
	}
	if preview.ID == "" || preview.Permissions.Digest == "" || len(preview.Permissions.Hosts) != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	if recorder := serve("/api/llm-router/dashboard/plugins/install-file?permissions_digest=other"); recorder.Code != http.StatusConflict {
		t.Fatalf("install with another digest: got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := serve("/api/llm-router/dashboard/plugins/install-file?permissions_digest=" + preview.Permissions.Digest); recorder.Code != http.StatusOK {
		t.Fatalf("install with the approved digest: got %d %s", recorder.Code, recorder.Body.String())
	}
}

// TestDockerConnectionRoutes guards the Docker settings routes: defaults on
// a fresh database, validation on write, 503 without the service, and the
// platform routes and connection kinds of each OS.
func TestDockerConnectionRoutes(t *testing.T) {
	serve := func(h *Handler, method, path, body string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		h.Register(mux)
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	if recorder := serve(&Handler{}, http.MethodGet, "/api/llm-router/dashboard/docker/connection", ""); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("without docker service: got %d", recorder.Code)
	}
	h := &Handler{dockerService: dockerhost.New(testutil.SetupTestSQLite(t))}
	recorder := serve(h, http.MethodGet, "/api/llm-router/dashboard/docker/connection", "")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"namespace":"llm-router"`) || !strings.Contains(recorder.Body.String(), `"dial_mode":"auto"`) {
		t.Fatalf("defaults: got %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = serve(h, http.MethodPut, "/api/llm-router/dashboard/docker/connection", `{"endpoint":"ssh://user@host","ssh_host_key":"not a key"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid host key: got %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = serve(h, http.MethodPut, "/api/llm-router/dashboard/docker/connection", `{"endpoint":"tcp://127.0.0.1:1","ssh_private_key":"secret"}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"has_ssh_private_key":true`) || strings.Contains(recorder.Body.String(), "secret\"") {
		t.Fatalf("store: got %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = serve(h, http.MethodPost, "/api/llm-router/dashboard/docker/connection/test", "")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreachable daemon test: got %d %s", recorder.Code, recorder.Body.String())
	}
	kinds, wslRoute, localRoute := `"connection_kinds":["ssh","unix","tcp"]`, http.StatusNotFound, http.StatusBadRequest
	switch runtime.GOOS {
	case "windows":
		kinds, wslRoute, localRoute = `"connection_kinds":["ssh","tcp","wsl"]`, http.StatusBadRequest, http.StatusNotFound
	case "freebsd":
		kinds, localRoute = `"connection_kinds":["ssh","tcp"]`, http.StatusNotFound
	}
	if recorder := serve(h, http.MethodGet, "/api/llm-router/dashboard/docker/connection", ""); !strings.Contains(recorder.Body.String(), kinds) {
		t.Fatalf("connection kinds: %s", recorder.Body.String())
	}
	recorder = serve(h, http.MethodPost, "/api/llm-router/dashboard/docker/wsl/distributions/bad%20name/setup", "")
	if recorder.Code != wslRoute {
		t.Fatalf("wsl route with an invalid distro name: got %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = serve(h, http.MethodPost, "/api/llm-router/dashboard/docker/local/probe", `{"path":"docker.sock"}`)
	if recorder.Code != localRoute {
		t.Fatalf("local probe with a relative path: got %d %s", recorder.Code, recorder.Body.String())
	}
}

// TestPerformanceRoute serves a snapshot of the router host. Without
// Docker it has one host, no containers and no Docker error.
func TestRankingRoute(t *testing.T) {
	mux := http.NewServeMux()
	(&Handler{}).Register(mux)
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/ranking", nil)
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("without the service: got %d %s", recorder.Code, recorder.Body.String())
	}

	mux = http.NewServeMux()
	(&Handler{rankingService: ranking.New(testutil.SetupTestSQLite(t))}).Register(mux)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status: got %d %s", recorder.Code, recorder.Body.String())
	}
	var status dataset.Status
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Source != dataset.SourceNone {
		t.Fatalf("status %+v, want no ranking before a load", status)
	}
}

func TestPerformanceRoute(t *testing.T) {
	database := filepath.Join(t.TempDir(), "router.sqlite3")
	if err := os.WriteFile(database, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := performance.New(performance.Options{DatabasePaths: []string{database}})
	if err != nil {
		t.Fatalf("performance service: %v", err)
	}
	t.Cleanup(service.Stop)
	mux := http.NewServeMux()
	(&Handler{}).Register(mux)
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/metrics/performance", nil)
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("without the service: got %d %s", recorder.Code, recorder.Body.String())
	}

	mux = http.NewServeMux()
	(&Handler{performanceService: service}).Register(mux)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("snapshot: got %d %s", recorder.Code, recorder.Body.String())
	}
	var snapshot performance.Snapshot
	if err := json.Unmarshal(recorder.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(snapshot.Hosts) != 1 || snapshot.Hosts[0].Role != performance.HostRouter || snapshot.DockerConfigured || snapshot.DockerError != "" {
		t.Fatalf("snapshot %+v", snapshot)
	}
	if snapshot.Containers == nil || !strings.Contains(recorder.Body.String(), `"containers":[]`) {
		t.Fatalf("containers must be an empty array: %s", recorder.Body.String())
	}
	host := snapshot.Hosts[0]
	if host.Storage.Router != 4 || host.Memory.Total <= 0 || host.Storage.Total <= 0 {
		t.Fatalf("router host %+v", host)
	}
}

func TestMetricsUsageRoute(t *testing.T) {
	mux := http.NewServeMux()
	(&Handler{metricsService: metrics.New(testutil.SetupTestSQLite(t), slog.Default())}).Register(mux)
	route := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/metrics/"+path, nil)
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	for _, path := range []string{"usage", "period"} {
		for _, invalid := range []string{"?period=1d", "?period=day&offset=1", "?period=day&offset=x"} {
			if recorder := route(path + invalid); recorder.Code != http.StatusBadRequest {
				t.Errorf("%s%s: got %d %s, want 400", path, invalid, recorder.Code, recorder.Body.String())
			}
		}
		if recorder := route(path); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"period":"hour"`) {
			t.Errorf("%s default period: got %d %s", path, recorder.Code, recorder.Body.String())
		}
	}
	if recorder := route("last-activity"); recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != `{"at":null,"period":"hour","offset":0}` {
		t.Errorf("last activity: got %d %s", recorder.Code, recorder.Body.String())
	}
	recorder := route("usage?period=day&offset=-1")
	if recorder.Code != http.StatusOK {
		t.Fatalf("usage: got %d %s", recorder.Code, recorder.Body.String())
	}
	var usage models.MetricsUsage
	if err := json.Unmarshal(recorder.Body.Bytes(), &usage); err != nil {
		t.Fatalf("decode usage: %v", err)
	}
	if usage.BinWidth != "1h" || usage.Offset != -1 || len(usage.Bins) == 0 || !usage.To.Before(usage.Now) {
		t.Fatalf("usage %+v", usage)
	}
	if !strings.Contains(recorder.Body.String(), `"models":[]`) {
		t.Fatalf("empty bins must carry an empty models array: %s", recorder.Body.String())
	}
}

func TestSPARoutesServeEmbeddedArchive(t *testing.T) {
	mux := http.NewServeMux()
	(&Handler{}).RegisterSPA(mux)

	rootRecorder := httptest.NewRecorder()
	mux.ServeHTTP(rootRecorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootRecorder.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rootRecorder.Code)
	}
	if contentType := rootRecorder.Header().Get("Content-Type"); !strings.Contains(contentType, "text/html") {
		t.Fatalf("GET / Content-Type = %q, want text/html", contentType)
	}
	if cacheControl := rootRecorder.Header().Get("Cache-Control"); cacheControl != "no-cache" {
		t.Fatalf("GET / Cache-Control = %q, want no-cache", cacheControl)
	}
	if rootRecorder.Body.Len() == 0 {
		t.Fatal("GET / returned empty body")
	}

	routeRecorder := httptest.NewRecorder()
	mux.ServeHTTP(routeRecorder, httptest.NewRequest(http.MethodGet, "/some/client/route", nil))
	if routeRecorder.Code != http.StatusOK || routeRecorder.Body.String() != rootRecorder.Body.String() {
		t.Fatalf("SPA fallback mismatch: status=%d len=%d", routeRecorder.Code, routeRecorder.Body.Len())
	}
	if cacheControl := routeRecorder.Header().Get("Cache-Control"); cacheControl != "no-cache" {
		t.Fatalf("GET /some/client/route Cache-Control = %q, want no-cache", cacheControl)
	}

	apiRecorder := httptest.NewRecorder()
	mux.ServeHTTP(apiRecorder, httptest.NewRequest(http.MethodGet, "/api/unknown", nil))
	if apiRecorder.Code != http.StatusNotFound || !strings.Contains(apiRecorder.Body.String(), `"unknown endpoint"`) {
		t.Fatalf("GET /api/unknown = %d %s", apiRecorder.Code, apiRecorder.Body.String())
	}

	redirectHandler := &Handler{}
	redirectHandler.SetDevRedirect("http://localhost:38080")
	redirectMux := http.NewServeMux()
	redirectHandler.RegisterSPA(redirectMux)
	redirectRecorder := httptest.NewRecorder()
	redirectMux.ServeHTTP(redirectRecorder, httptest.NewRequest(http.MethodGet, "/models?tab=all", nil))
	if redirectRecorder.Code != http.StatusFound || redirectRecorder.Header().Get("Location") != "http://localhost:38080/models?tab=all" {
		t.Fatalf("dev redirect = %d %q", redirectRecorder.Code, redirectRecorder.Header().Get("Location"))
	}
}
