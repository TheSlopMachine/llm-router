package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

func newTestV1Mux(t *testing.T, fixture mockplugin.Fixture, rules models.AccessRules) (*http.ServeMux, string, string) {
	t.Helper()
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, fixture, rules)
	mux := http.NewServeMux()
	handler.Register(mux)
	return mux, providerID, rawKey
}

func assertOpenAIErrorEnvelope(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, wantStatus, recorder.Body.String())
	}
	var envelope models.OpenAIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode openai error: %v (%s)", err, recorder.Body.String())
	}
	if envelope.Error.Code != wantCode {
		t.Errorf("error.code = %q, want %q", envelope.Error.Code, wantCode)
	}
}

func assertAnthropicErrorEnvelope(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantType string) {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, wantStatus, recorder.Body.String())
	}
	var envelope struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode anthropic error: %v (%s)", err, recorder.Body.String())
	}
	if envelope.Type != "error" || envelope.Error.Type != wantType || envelope.Error.Message == "" {
		t.Errorf("anthropic error = %+v, want type=error error.type=%q", envelope, wantType)
	}
}

func assertGoogleErrorEnvelope(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantRPCStatus string) {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, wantStatus, recorder.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode google error: %v (%s)", err, recorder.Body.String())
	}
	if envelope.Error.Code != wantStatus || envelope.Error.Status != wantRPCStatus {
		t.Errorf("google error = %+v, want code=%d status=%q", envelope, wantStatus, wantRPCStatus)
	}
}

func TestEdgeAuthAndTokenDenyEnvelopes(t *testing.T) {
	t.Parallel()
	mux, providerID, rawKey := newTestV1Mux(t, mockplugin.Chat(), models.AccessRules{
		AllowedProviders: []string{"mockplugin-chat"},
		AllowedModels:    []models.ModelId{"mockplugin-chat/allowed-only"},
	})

	t.Run("missing and invalid token on openai", func(t *testing.T) {
		t.Parallel()
		for _, auth := range []string{"", "Bearer invalid-token"} {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+providerID+`/chat","messages":[{"role":"user","content":"hi"}]}`))
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("auth=%q: status = %d, want 401", auth, rec.Code)
			}
		}
	})

	t.Run("provider and model deny on openai via x-api-key", func(t *testing.T) {
		t.Parallel()
		reqProvider := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"other/m","messages":[{"role":"user","content":"hi"}]}`))
		reqProvider.Header.Set("x-api-key", rawKey)
		recProvider := httptest.NewRecorder()
		mux.ServeHTTP(recProvider, reqProvider)
		assertOpenAIErrorEnvelope(t, recProvider, http.StatusForbidden, "provider_not_allowed")

		reqModel := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+providerID+`/chat","messages":[{"role":"user","content":"hi"}]}`))
		reqModel.Header.Set("x-api-key", rawKey)
		recModel := httptest.NewRecorder()
		mux.ServeHTTP(recModel, reqModel)
		assertOpenAIErrorEnvelope(t, recModel, http.StatusForbidden, "model_not_allowed")
	})

	t.Run("model deny on anthropic envelope", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+providerID+`/chat","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("x-api-key", rawKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		assertAnthropicErrorEnvelope(t, rec, http.StatusForbidden, "invalid_request_error")
		if got := rec.Header().Get("anthropic-version"); got != "2023-06-01" {
			t.Errorf("anthropic-version echo = %q, want 2023-06-01", got)
		}
	})

	t.Run("unknown v1 route answers json 404", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/v1/does-not-exist", nil)
		req.Header.Set("Authorization", "Bearer "+rawKey)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		assertOpenAIErrorEnvelope(t, rec, http.StatusNotFound, "invalid_request_error")
	})
}

func TestEdgeInvalidJSONAndValidationAcrossProtocols(t *testing.T) {
	t.Parallel()
	mux, providerID, rawKey := newTestV1Mux(t, mockplugin.Chat(), models.AccessRules{
		AllowAllProviders: true,
		AllowAllModels:    true,
	})

	t.Run("openai malformed json and missing fields", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"model":`, `[]`, `{"messages":[{"role":"user","content":"hi"}]}`, `{"model":"` + providerID + `/chat","messages":[]}`} {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+rawKey)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			assertOpenAIErrorEnvelope(t, rec, http.StatusBadRequest, "invalid_request_error")
		}
	})

	t.Run("anthropic malformed json and missing fields", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"model":`, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, `{"model":"` + providerID + `/chat","messages":[{"role":"user","content":"hi"}]}`} {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("x-api-key", rawKey)
			req.Header.Set("anthropic-version", "2023-06-01")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			assertAnthropicErrorEnvelope(t, rec, http.StatusBadRequest, "invalid_request_error")
		}
	})

	t.Run("google malformed json and invalid schema", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"contents":`, `{"contents":[]}`, `{"cachedContent":"cachedContents/1","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`} {
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/chat:generateContent", strings.NewReader(body))
			req.Header.Set("x-goog-api-key", rawKey)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			assertGoogleErrorEnvelope(t, rec, http.StatusBadRequest, "INVALID_ARGUMENT")
		}
	})

	t.Run("oversized json body returns 413", func(t *testing.T) {
		t.Parallel()
		oversized := `{"model":"` + providerID + `/chat","messages":[{"role":"user","content":"` + strings.Repeat("a", int(maxJSONBodyBytes)+32) + `"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(oversized))
		req.Header.Set("Authorization", "Bearer "+rawKey)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		assertOpenAIErrorEnvelope(t, rec, http.StatusRequestEntityTooLarge, "invalid_request_error")
	})
}
