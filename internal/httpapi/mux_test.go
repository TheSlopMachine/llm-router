package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "github.com/TheSlopMachine/llm-router/internal/api/v1"
	"github.com/TheSlopMachine/llm-router/internal/dashboard"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
)

// TestMuxesBuildCleanly guards route pattern registration: net/http
// panics on conflicting patterns, which would take the server down at
// startup. Every prefix must mount without conflict on both listeners.
func TestMuxesBuildCleanly(t *testing.T) {
	BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler())
	BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})
}

// TestPublicMuxNeverServesHTMLForAPI drives unknown paths through the
// public mux: API prefixes answer JSON, never dashboard HTML or
// redirects. Bare /v1 and /api count as API prefixes.
func TestPublicMuxNeverServesHTMLForAPI(t *testing.T) {
	mux := BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler())

	for _, path := range []string{
		"/v1", "/v1/", "/v1/unknown", "/v1/models",
		"/v1beta", "/v1beta/", "/v1beta/unknown", "/v1beta/models",
		"/v1internal:generateContent",
		"/api", "/api/", "/api/llm-router/unknown",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			request := httptest.NewRequest(method, path, nil)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			response := recorder.Result()
			contentType := response.Header.Get("Content-Type")
			if !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("%s %s: Content-Type = %q, want application/json", method, path, contentType)
			}
			if location := response.Header.Get("Location"); location != "" {
				t.Errorf("%s %s: redirected to %q, want JSON body", method, path, location)
			}
			if response.StatusCode < 400 {
				t.Errorf("%s %s: status = %d, want 4xx", method, path, response.StatusCode)
			}
		}
	}
}

// TestPublicMuxKeepsDashboardHTMLOutsideAPI verifies lookalike paths
// (/v10, /apix) stay dashboard routes: prefix matching is exact-or-slash,
// never a raw string prefix.
func TestPublicMuxKeepsDashboardHTMLOutsideAPI(t *testing.T) {
	mux := BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler())

	for _, path := range []string{"/", "/v10", "/apix", "/v1models", "/login", "/update"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		response := recorder.Result()
		contentType := response.Header.Get("Content-Type")
		if !strings.HasPrefix(contentType, "text/html") {
			t.Errorf("GET %s: Content-Type = %q, want text/html", path, contentType)
		}
		if location := response.Header.Get("Location"); location != "" {
			t.Errorf("GET %s: redirected to %q, want SPA HTML", path, location)
		}
	}
}

// TestPrivateMuxServesNoDashboard verifies the admin listener answers
// JSON everywhere: API paths behave as on public, and SPA paths
// (/, /login, /assets) return JSON 404 instead of HTML or redirects.
func TestPrivateMuxServesNoDashboard(t *testing.T) {
	mux := BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})

	for _, path := range []string{
		"/", "/login", "/bootstrap", "/assets/app.js", "/icons/x",
		"/v1", "/v1/", "/v1/unknown",
		"/v1beta", "/v1beta/", "/v1beta/unknown",
		"/v1internal:generateContent",
		"/api", "/api/", "/api/llm-router/unknown",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			request := withSource(method, path, requestsource.RequestSourcePrivate)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			response := recorder.Result()
			contentType := response.Header.Get("Content-Type")
			if !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("%s %s: Content-Type = %q, want application/json", method, path, contentType)
			}
			if location := response.Header.Get("Location"); location != "" {
				t.Errorf("%s %s: redirected to %q, want JSON body", method, path, location)
			}
			if response.StatusCode < 400 {
				t.Errorf("%s %s: status = %d, want 4xx", method, path, response.StatusCode)
			}
		}
	}
}

// TestPrivateMuxSkipsAuthentication verifies service-free routes pass
// without session cookie or bearer token on private source: logout and
// model listing answer 200. The public contrast on model listing (401)
// proves the source gates the bearer path; the dashboard gate is pinned
// in-package by TestRequireAuthBranchesOnSource.
func TestPrivateMuxSkipsAuthentication(t *testing.T) {
	mux := BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/llm-router/logout"},
		{http.MethodGet, "/v1/models"},
	} {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, withSource(tc.method, tc.path, requestsource.RequestSourcePrivate))
		if recorder.Code != http.StatusOK {
			t.Errorf("private %s %s: got %d (%s), want 200", tc.method, tc.path, recorder.Code, recorder.Body.String())
		}
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, withSource(http.MethodGet, "/v1/models", requestsource.RequestSourcePublic))
	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("public GET /v1/models: got %d (%s), want 401", recorder.Code, recorder.Body.String())
	}
}

func withSource(method, path string, source requestsource.RequestSource) *http.Request {
	request := httptest.NewRequest(method, path, nil)
	return request.WithContext(requestsource.ContextWithSource(request.Context(), source))
}

// TestPublicMuxOmitsProfilerByDefault pins that the shared public mux
// does not serve pprof until a development build registers it.
func TestPublicMuxOmitsProfilerByDefault(t *testing.T) {
	mux := BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler())
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if strings.Contains(recorder.Body.String(), "Types of profiles available") {
		t.Fatal("public mux served the pprof index without RegisterProfiler")
	}
}

// TestRegisterProfilerServesLeakProfiles checks the standard endpoints a
// heap investigation needs: index, heap with gc=1, and goroutine dumps.
func TestRegisterProfilerServesLeakProfiles(t *testing.T) {
	mux := BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})
	RegisterProfiler(mux)

	index := httptest.NewRecorder()
	mux.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if index.Code != http.StatusOK {
		t.Fatalf("GET /debug/pprof/: status %d", index.Code)
	}
	body := index.Body.String()
	for _, name := range []string{"heap", "allocs", "goroutine", "threadcreate", "block", "mutex", "cmdline"} {
		if !strings.Contains(body, name) {
			t.Errorf("pprof index missing %q", name)
		}
	}

	heap := httptest.NewRecorder()
	mux.ServeHTTP(heap, httptest.NewRequest(http.MethodGet, "/debug/pprof/heap?gc=1", nil))
	if heap.Code != http.StatusOK {
		t.Fatalf("GET /debug/pprof/heap?gc=1: status %d", heap.Code)
	}
	if contentType := heap.Header().Get("Content-Type"); contentType != "application/octet-stream" {
		t.Errorf("heap Content-Type = %q, want application/octet-stream", contentType)
	}
	if heap.Body.Len() < 2 || heap.Body.Bytes()[0] != 0x1f || heap.Body.Bytes()[1] != 0x8b {
		t.Error("heap profile is not gzip pprof data")
	}

	for _, debug := range []string{"1", "2"} {
		dump := httptest.NewRecorder()
		mux.ServeHTTP(dump, httptest.NewRequest(http.MethodGet, "/debug/pprof/goroutine?debug="+debug, nil))
		if dump.Code != http.StatusOK {
			t.Fatalf("GET /debug/pprof/goroutine?debug=%s: status %d", debug, dump.Code)
		}
		if !strings.Contains(dump.Body.String(), "goroutine") {
			t.Errorf("goroutine debug=%s dump missing goroutine text", debug)
		}
	}

	cmdline := httptest.NewRecorder()
	mux.ServeHTTP(cmdline, httptest.NewRequest(http.MethodGet, "/debug/pprof/cmdline", nil))
	if cmdline.Code != http.StatusOK {
		t.Fatalf("GET /debug/pprof/cmdline: status %d", cmdline.Code)
	}
}

// TestPrivateMuxOmitsProfilerByDefault pins that the admin mux does not
// serve pprof until a development build registers it.
func TestPrivateMuxOmitsProfilerByDefault(t *testing.T) {
	mux := BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, withSource(http.MethodGet, "/debug/pprof/heap", requestsource.RequestSourcePrivate))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("private GET /debug/pprof/heap: got %d, want 404", recorder.Code)
	}
	if strings.Contains(recorder.Header().Get("Content-Type"), "octet-stream") {
		t.Fatal("private mux served a heap profile")
	}
}

// TestPublicMuxOmitsProfilerAfterPrivateRegister keeps pprof off the
// public listener when the admin mux serves it.
func TestPublicMuxOmitsProfilerAfterPrivateRegister(t *testing.T) {
	privateMux := BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{})
	RegisterProfiler(privateMux)
	publicMux := BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler())
	recorder := httptest.NewRecorder()
	publicMux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/heap", nil))
	if strings.Contains(recorder.Header().Get("Content-Type"), "octet-stream") {
		t.Fatal("public mux served a heap profile")
	}
	if strings.Contains(recorder.Body.String(), "goroutine profile") {
		t.Fatal("public mux served the pprof index")
	}
}

// TestShutdownRouteIsGone verifies that neither mux serves the removed
// shutdown route: `daemon stop` stops the server gracefully instead.
func TestShutdownRouteIsGone(t *testing.T) {
	cases := []struct {
		name   string
		mux    http.Handler
		source requestsource.RequestSource
	}{
		{"private", BuildPrivateMux(&v1.Handler{}, &dashboard.Handler{}), requestsource.RequestSourcePrivate},
		{"public", BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.NotFoundHandler()), requestsource.RequestSourcePublic},
	}
	for _, testCase := range cases {
		recorder := httptest.NewRecorder()
		testCase.mux.ServeHTTP(recorder, withSource(http.MethodPost, "/api/llm-router/shutdown", testCase.source))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("%s shutdown: got %d (%s), want 404", testCase.name, recorder.Code, recorder.Body.String())
		}
	}
}
