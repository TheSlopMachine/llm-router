package generic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestCustomAdapterRoutesThroughProxyPool(t *testing.T) {
	ctx := context.Background()
	proxySvc, err := proxypool.New(testutil.SetupTestSQLite(t))
	if err != nil {
		t.Fatalf("new proxypool: %v", err)
	}

	var proxiedHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxiedHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-proxy",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "via-proxy"}}},
		})
	}))
	defer proxySrv.Close()

	if _, err := proxySvc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "custom-exit",
		Name:    "Custom Exit",
		Entries: []models.ProxyEntry{{URL: proxySrv.URL, Country: "US"}},
	}); err != nil {
		t.Fatalf("save custom pool: %v", err)
	}

	adapter := &Adapter{}
	adapter.SetProxyService(proxySvc)

	creds := []*models.Credential{{ID: "c1", Data: map[string]any{"api_key": "sk-test-123456"}}}
	req := &models.ChatCompletionRequest{
		Model:    "custom/my-model",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	}
	// Use a public-looking hostname so netguard's PublicHostLiteral allows it on the proxied leg;
	// the local httptest proxy answers without dialing out.
	cfg := map[string]any{
		"base_url": "http://api.example.com/v1",
		"proxy":    map[string]any{"pool": "custom-exit", "countries": []string{"US"}},
	}
	resp, err := adapter.Complete(ctx, creds, req, cfg)
	if err != nil {
		t.Fatalf("Complete via proxy: %v", err)
	}
	if proxiedHits.Load() != 1 || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "via-proxy" {
		t.Fatalf("unexpected response: hits=%d resp=%+v", proxiedHits.Load(), resp)
	}

	// Direct mode (no proxy config) hits a local server directly.
	var directHits atomic.Int32
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-direct","choices":[{"index":0,"message":{"role":"assistant","content":"direct"}}]}`)
	}))
	defer directSrv.Close()

	resp2, err := adapter.Complete(ctx, creds, req, map[string]any{"base_url": directSrv.URL})
	if err != nil {
		t.Fatalf("Complete direct: %v", err)
	}
	if directHits.Load() != 1 || resp2.Choices[0].Message.Content != "direct" {
		t.Fatalf("unexpected direct response: hits=%d resp=%+v", directHits.Load(), resp2)
	}
}
