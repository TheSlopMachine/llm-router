package httpapi

import (
	"net/http"
	"testing"

	v1 "github.com/TheSlopMachine/llm-router/internal/api/v1"
	"github.com/TheSlopMachine/llm-router/internal/dashboard"
)

// TestPeerMuxServesStatelessRoutesOnly pins what a member of a network may
// reach: the stateless pipeline routes, never /api, model lists or routes
// that store records on the executing node.
func TestPeerMuxServesStatelessRoutesOnly(t *testing.T) {
	mux := BuildPeerMux(&v1.Handler{})
	allowed := []struct{ method, path string }{
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/embeddings"},
		{http.MethodPost, "/v1/images/generations"},
		{http.MethodPost, "/v1/images/edits"},
		{http.MethodPost, "/v1/images/variations"},
		{http.MethodPost, "/v1/audio/transcriptions"},
		{http.MethodPost, "/v1/audio/translations"},
		{http.MethodPost, "/v1/audio/speech"},
		{http.MethodPost, "/v1/moderations"},
		{http.MethodPost, "/v1/videos"},
		{http.MethodGet, "/v1/videos/job"},
		{http.MethodGet, "/v1/videos/job/content"},
	}
	for _, route := range allowed {
		request, err := http.NewRequest(route.method, route.path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		if _, pattern := mux.Handler(request); pattern == "/" || pattern == "" {
			t.Errorf("%s %s is not served", route.method, route.path)
		}
	}
	refused := []struct{ method, path string }{
		{http.MethodGet, "/api/llm-router/dashboard/networks"},
		{http.MethodGet, "/v1/models"},
		{http.MethodPost, "/v1/responses"},
		{http.MethodPost, "/v1/threads"},
		{http.MethodPost, "/v1/messages/batches"},
		{http.MethodPost, "/v1/messages"},
		{http.MethodPost, "/v1/assistants"},
	}
	for _, route := range refused {
		request, err := http.NewRequest(route.method, route.path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		if _, pattern := mux.Handler(request); pattern != "/" {
			t.Errorf("%s %s reaches pattern %q, want the 404 fallback", route.method, route.path, pattern)
		}
	}
}

// TestPublicMuxServesPeerLinks pins the link path outside dashboard auth.
func TestPublicMuxServesPeerLinks(t *testing.T) {
	served := false
	mux := BuildPublicMux(&v1.Handler{}, &dashboard.Handler{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
	request, err := http.NewRequest(http.MethodGet, "/cluster/link?network=n", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	handler, _ := mux.Handler(request)
	handler.ServeHTTP(nil, request)
	if !served {
		t.Fatal("the public mux does not route peer links")
	}
}
