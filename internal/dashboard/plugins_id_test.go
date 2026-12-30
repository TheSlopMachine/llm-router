package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

var slashIDPluginSource = testPluginSource("tester/slash-id", "Slash ID", "1.0.0", "slash-type", []string{"example.com"}, "")

// TestPluginIDRoutesAcceptEncodedSlashes locks the ID contract: record IDs
// always contain one slash (author/plugin), so clients must send them
// encoded (as the dashboard frontend does with encodeURIComponent) and the
// API must resolve them back to the record.
func TestPluginIDRoutesAcceptEncodedSlashes(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	record, err := luaService.InstallSQLite(context.Background(), []byte(slashIDPluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if !strings.Contains(record.ID, "/") {
		t.Fatalf("fixture must produce a slash ID, got %q", record.ID)
	}
	h := &Handler{luaService: luaService}
	mux := http.NewServeMux()
	h.Register(mux)

	serve := func(method, target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, target, nil)
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}

	raw := "/api/llm-router/dashboard/plugins/" + record.ID
	if got := serve(http.MethodGet, raw); got.Code == http.StatusOK {
		t.Logf("note: raw slashes resolve (mux behavior change)")
	}
	encoded := "/api/llm-router/dashboard/plugins/" + url.PathEscape(record.ID)
	if got := serve(http.MethodGet, encoded); got.Code != http.StatusOK {
		t.Fatalf("encoded GET: got %d (%s)", got.Code, got.Body.String())
	}
	if got := serve(http.MethodDelete, encoded); got.Code != http.StatusOK {
		t.Fatalf("encoded DELETE: got %d (%s)", got.Code, got.Body.String())
	}
	if got := serve(http.MethodGet, encoded); got.Code == http.StatusOK {
		t.Fatal("deleted plugin must be gone")
	}
}

func TestPluginUpdateTogglesDisabled(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	record, err := luaService.InstallSQLite(context.Background(), []byte(slashIDPluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	handler := &Handler{luaService: luaService}
	mux := http.NewServeMux()
	handler.Register(mux)
	encoded := "/api/llm-router/dashboard/plugins/" + url.PathEscape(record.ID)

	serve := func(method, target string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		} else {
			reader = bytes.NewReader(nil)
		}
		request := httptest.NewRequest(method, target, reader)
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	decodeDisabled := func(payload []byte) bool {
		t.Helper()
		var view struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.Unmarshal(payload, &view); err != nil {
			t.Fatalf("decode plugin view: %v", err)
		}
		return view.Disabled
	}

	if got := serve(http.MethodGet, encoded, nil); got.Code != http.StatusOK {
		t.Fatalf("initial GET: got %d (%s)", got.Code, got.Body.String())
	} else if decodeDisabled(got.Body.Bytes()) {
		t.Fatal("fresh install must stay enabled")
	}
	if got := serve(http.MethodPut, encoded, []byte(`{"disabled":true}`)); got.Code != http.StatusOK {
		t.Fatalf("disable PUT: got %d (%s)", got.Code, got.Body.String())
	} else if !decodeDisabled(got.Body.Bytes()) {
		t.Fatal("disable PUT must return disabled true")
	}
	if got := serve(http.MethodGet, encoded, nil); got.Code != http.StatusOK {
		t.Fatalf("GET after disable: got %d (%s)", got.Code, got.Body.String())
	} else if !decodeDisabled(got.Body.Bytes()) {
		t.Fatal("disabled flag must persist across reads")
	}
	if _, err := luaService.Lookup("slash-type"); err == nil {
		t.Fatal("disabled type must leave the registry")
	}
	if got := serve(http.MethodPut, encoded, []byte(`{"disabled":false}`)); got.Code != http.StatusOK {
		t.Fatalf("enable PUT: got %d (%s)", got.Code, got.Body.String())
	} else if decodeDisabled(got.Body.Bytes()) {
		t.Fatal("enable PUT must return disabled false")
	}
	if _, err := luaService.Lookup("slash-type"); err != nil {
		t.Fatalf("lookup after enable: %v", err)
	}
	if got := serve(http.MethodPut, encoded, []byte(`{}`)); got.Code != http.StatusBadRequest {
		t.Fatalf("empty PUT must fail, got %d (%s)", got.Code, got.Body.String())
	}
}

func TestPluginsListLegacyProxyPluginSerializesEmptySubsystems(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	now := time.Now().UTC()
	legacyRow := record.Plugin{
		ID:               "theslopmachine/legacy-proxy",
		DisplayName:      "Legacy Proxy",
		Author:           "TheSlopMachine",
		Version:          "1.0.0",
		PluginAPIVersion: "1.4",
		Description:      "Legacy proxy list",
		OriginPath:       "llm-router-plugins/legacy-proxy.lua",
		Declarations:     map[string]any{"handlers": map[string]any{}, "proxy_source_keys": nil},
		Source:           []byte("-- legacy proxy plugin"),
		InstalledAt:      now,
		UpdatedAt:        now,
	}
	if err := query.Create(ctx, database.Handle, &legacyRow); err != nil {
		t.Fatalf("seed legacy proxy plugin: %v", err)
	}
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	handler := &Handler{luaService: luaService}
	mux := http.NewServeMux()
	handler.Register(mux)

	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugins", nil)
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET plugins: %d (%s)", recorder.Code, recorder.Body.String())
	}
	var payload []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode plugins: %v", err)
	}
	if len(payload) != 1 {
		t.Fatalf("plugins count = %d, want 1", len(payload))
	}
	if _, ok := payload[0]["subsystems"].([]any); !ok {
		t.Fatalf("subsystems = %#v, want JSON array []", payload[0]["subsystems"])
	}
	if _, ok := payload[0]["type_keys"].([]any); !ok {
		t.Fatalf("type_keys = %#v, want JSON array []", payload[0]["type_keys"])
	}
}
