package v1

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
)

func restrictedMockGrant() *models.Grant {
	return &models.Grant{
		Subject:   models.GrantSubjectToken,
		SubjectID: "tok_restricted",
		Rules: models.AccessRules{
			AllowedProviders: []string{"other"},
			AllowedModels:    []models.ModelId{"other/m"},
		},
	}
}

func multipartModelRequest(t *testing.T, target, modelName string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", modelName); err != nil {
		t.Fatalf("write model field: %v", err)
	}
	if err := writer.WriteField("prompt", "edit"); err != nil {
		t.Fatalf("write prompt field: %v", err)
	}
	part, err := writer.CreateFormFile("image", "img.png")
	if err != nil {
		t.Fatalf("create image file: %v", err)
	}
	if _, err := part.Write([]byte("pngdata")); err != nil {
		t.Fatalf("write image bytes: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, target, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

func TestSecondaryEndpointsDenyRestrictedGrant(t *testing.T) {
	handler := &Handler{}
	grant := restrictedMockGrant()

	cases := []struct {
		name    string
		request func() *http.Request
		call    func(http.ResponseWriter, *http.Request, *models.Grant)
	}{
		{
			name: "legacyCompletions",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"mock/m","prompt":"hi"}`))
			},
			call: handler.legacyCompletions,
		},
		{
			name: "moderations",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/moderations", strings.NewReader(`{"model":"mock/m","input":"hi"}`))
			},
			call: handler.moderations,
		},
		{
			name:    "imageEdits",
			request: func() *http.Request { return multipartModelRequest(t, "/v1/images/edits", "mock/m") },
			call:    handler.imageEdits,
		},
		{
			name:    "imageVariations",
			request: func() *http.Request { return multipartModelRequest(t, "/v1/images/variations", "mock/m") },
			call:    handler.imageVariations,
		},
		{
			name: "createAssistant",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/assistants", strings.NewReader(`{"model":"mock/m"}`))
			},
			call: handler.createAssistant,
		},
		{
			name: "updateAssistant",
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/assistants/asst_1", strings.NewReader(`{"model":"mock/m"}`))
				req.SetPathValue("assistant_id", "asst_1")
				return req
			},
			call: handler.updateAssistant,
		},
		{
			name: "createRun",
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/threads/thread_1/runs", strings.NewReader(`{"assistant_id":"asst_1","model":"mock/m"}`))
				req.SetPathValue("thread_id", "thread_1")
				return req
			},
			call: handler.createRun,
		},
		{
			name: "anthropicCountTokens",
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"mock/m","messages":[{"role":"user","content":"hi"}]}`))
				req.Header.Set("anthropic-version", "2023-06-01")
				return req
			},
			call: handler.anthropicCountTokens,
		},
		{
			name: "anthropicComplete",
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/complete", strings.NewReader(`{"model":"mock/m","prompt":"\n\nHuman: hi\n\nAssistant:","max_tokens_to_sample":10}`))
				req.Header.Set("anthropic-version", "2023-06-01")
				return req
			},
			call: handler.anthropicComplete,
		},
		{
			name: "createResponse",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"mock/m","input":"hi"}`))
			},
			call: handler.createResponse,
		},
		{
			name: "countResponseInputTokens",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", strings.NewReader(`{"model":"mock/m","input":"hi"}`))
			},
			call: handler.countResponseInputTokens,
		},
		{
			name: "createBatch",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/messages/batches", strings.NewReader(`{"requests":[{"custom_id":"1","params":{"model":"mock/m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}}]}`))
			},
			call: handler.createBatch,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			testCase.call(recorder, testCase.request(), grant)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("%s status = %d, want 403, body=%s", testCase.name, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestLookupVisibleModelHidesDisallowedAndPeerAuthRequiresGrant(t *testing.T) {
	handler := &Handler{}
	grant := restrictedMockGrant()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/models/mock/m", nil)
	if _, ok := handler.lookupVisibleModel(recorder, request, grant, "mock/m"); ok {
		t.Fatal("disallowed model must not be visible")
	}
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("disallowed lookupVisibleModel status = %d, want 404", recorder.Code)
	}

	// Peer request without a network grant in context fails closed with 401.
	called := false
	wrapped := handler.auth(func(w http.ResponseWriter, r *http.Request, g *models.Grant) {
		called = true
	})
	peerReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	peerReq = peerReq.WithContext(requestsource.ContextWithSource(peerReq.Context(), requestsource.RequestSourcePeer))
	peerRec := httptest.NewRecorder()
	wrapped(peerRec, peerReq)
	if called || peerRec.Code != http.StatusUnauthorized {
		t.Fatalf("peer without grant: called=%v status=%d", called, peerRec.Code)
	}
}
