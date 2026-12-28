package generic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

const customModel = models.ModelId("custom:acme/gpt-upstream")

func credentialOf(apiKey string) *models.Credential {
	return &models.Credential{ID: "cred-" + apiKey, Data: map[string]any{"api_key": apiKey}}
}

func configFor(server *httptest.Server) map[string]any {
	return map[string]any{"base_url": server.URL + "/v1/"}
}

func chatRequestFor(model models.ModelId) *models.ChatCompletionRequest {
	return &models.ChatCompletionRequest{
		Model:    model,
		Messages: []models.ChatMessage{{Role: "user", Content: "hello"}},
	}
}

func assertProviderError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var providerError *models.ProviderError
	if !errors.As(err, &providerError) {
		t.Fatalf("want ProviderError, got %T: %v", err, err)
	}
	if providerError.StatusCode != status || providerError.Code != code {
		t.Fatalf("got status=%d code=%q, want status=%d code=%q", providerError.StatusCode, providerError.Code, status, code)
	}
}

func TestValidateCredentials(t *testing.T) {
	t.Parallel()
	adapter := &Adapter{}
	cases := []struct {
		name    string
		data    map[string]any
		wantErr bool
	}{
		{"missing key", map[string]any{}, true},
		{"blank key", map[string]any{"api_key": "   "}, true},
		{"seven characters", map[string]any{"api_key": "1234567"}, true},
		{"eight characters", map[string]any{"api_key": "12345678"}, false},
		{"padded eight characters", map[string]any{"api_key": "  12345678 "}, false},
		{"non-string key", map[string]any{"api_key": 12345678}, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			err := adapter.ValidateCredentials(testCase.data)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("error = %v, want error: %v", err, testCase.wantErr)
			}
		})
	}
}

func TestBaseURLFromConfig(t *testing.T) {
	t.Parallel()
	got, err := baseURLFromConfig(map[string]any{"base_url": " https://example.test/v1/ "})
	if err != nil || got != "https://example.test/v1" {
		t.Fatalf("trimmed URL: %q %v", got, err)
	}
	for _, bad := range []map[string]any{nil, {}, {"base_url": ""}, {"base_url": "ftp://example.test"}, {"base_url": "example.test"}, {"base_url": 7}} {
		if _, err := baseURLFromConfig(bad); err == nil {
			t.Errorf("config %v must be rejected", bad)
		}
	}
}

func TestWithCredentialFailover(t *testing.T) {
	t.Parallel()
	pool := []*models.Credential{credentialOf("first-key"), nil, credentialOf("third-key")}

	t.Run("first success wins", func(t *testing.T) {
		t.Parallel()
		var seen []string
		got, err := withCredentialFailover(pool, func(apiKey string) (string, error) {
			seen = append(seen, apiKey)
			return "ok:" + apiKey, nil
		})
		if err != nil || got != "ok:first-key" {
			t.Fatalf("got %q %v", got, err)
		}
		if len(seen) != 1 {
			t.Fatalf("later credentials must stay untouched, saw %v", seen)
		}
	})

	t.Run("falls through to a later credential", func(t *testing.T) {
		t.Parallel()
		var seen []string
		got, err := withCredentialFailover(pool, func(apiKey string) (string, error) {
			seen = append(seen, apiKey)
			if apiKey != "third-key" {
				return "", errors.New("rejected " + apiKey)
			}
			return "ok", nil
		})
		if err != nil || got != "ok" {
			t.Fatalf("got %q %v", got, err)
		}
		if strings.Join(seen, ",") != "first-key,,third-key" {
			t.Fatalf("attempt order %q (a nil credential tries an empty key)", strings.Join(seen, ","))
		}
	})

	t.Run("last error wins when all fail", func(t *testing.T) {
		t.Parallel()
		_, err := withCredentialFailover(pool, func(apiKey string) (string, error) {
			return "", errors.New("rejected " + apiKey)
		})
		if err == nil || err.Error() != "rejected third-key" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("empty pool fails closed", func(t *testing.T) {
		t.Parallel()
		_, err := withCredentialFailover(nil, func(string) (string, error) { return "never", nil })
		if err == nil || !strings.Contains(err.Error(), "no credentials available") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestCompleteSendsRewrittenModelAndBearerKey(t *testing.T) {
	t.Parallel()
	var gotAuthorization, gotModel, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthorization = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		gotModel, _ = payload["model"].(string)
		_ = json.NewEncoder(w).Encode(models.ChatCompletionResponse{
			ID:      "upstream-1",
			Choices: []models.ChatCompletionChoice{{Message: models.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
		})
	}))
	t.Cleanup(server.Close)

	response, err := (&Adapter{}).Complete(context.Background(), []*models.Credential{credentialOf("secret-key")}, chatRequestFor(customModel), configFor(server))
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if response.ID != "upstream-1" || response.Choices[0].Message.Content != "hi" {
		t.Fatalf("response: %+v", response)
	}
	if gotAuthorization != "Bearer secret-key" {
		t.Errorf("authorization %q", gotAuthorization)
	}
	if gotModel != "gpt-upstream" {
		t.Errorf("upstream model %q, want the bare name", gotModel)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path %q", gotPath)
	}
}

func TestCompleteFailsOverAcrossCredentials(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.Header.Get("Authorization") == "Bearer bad-key-1" {
			http.Error(w, `{"error":"quota"}`, http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(models.ChatCompletionResponse{ID: "second"})
	}))
	t.Cleanup(server.Close)

	response, err := (&Adapter{}).Complete(context.Background(),
		[]*models.Credential{credentialOf("bad-key-1"), credentialOf("good-key")}, chatRequestFor(customModel), configFor(server))
	if err != nil || response.ID != "second" {
		t.Fatalf("response %+v err %v", response, err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts %d, want 2", attempts.Load())
	}
}

func TestCompleteUpstreamStatusMapsToProviderError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		code   string
	}{
		{http.StatusBadRequest, "invalid_request_error"},
		{http.StatusUnauthorized, "authentication_error"},
		{http.StatusPaymentRequired, "payment_required"},
		{http.StatusNotFound, "not_found"},
		{http.StatusTooManyRequests, "rate_limit"},
		{http.StatusInternalServerError, "server_error"},
		{http.StatusBadGateway, "server_error"},
		{http.StatusTeapot, "server_error"},
	}
	for _, testCase := range cases {
		t.Run(http.StatusText(testCase.status), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "upstream says no", testCase.status)
			}))
			t.Cleanup(server.Close)
			_, err := (&Adapter{}).Complete(context.Background(), []*models.Credential{credentialOf("some-key")}, chatRequestFor(customModel), configFor(server))
			assertProviderError(t, err, testCase.status, testCase.code)
			if !strings.Contains(err.Error(), "upstream says no") {
				t.Errorf("message must carry the upstream body: %v", err)
			}
		})
	}
}

func TestClassifyHTTPErrorBoundsAndDefaultsMessage(t *testing.T) {
	t.Parallel()
	err := classifyHTTPError(http.StatusBadGateway, "   ")
	var providerError *models.ProviderError
	if !errors.As(err, &providerError) || providerError.Message != "unexpected status 502" {
		t.Fatalf("empty body message: %+v", providerError)
	}
	long := strings.Repeat("x", 3000)
	err = classifyHTTPError(http.StatusBadGateway, long)
	if !errors.As(err, &providerError) {
		t.Fatal("want ProviderError")
	}
	if !strings.HasSuffix(providerError.Message, "[truncated]") || len(providerError.Message) > 1024+len("…[truncated]") {
		t.Fatalf("message not bounded: %d bytes", len(providerError.Message))
	}
	exact := strings.Repeat("y", 1024)
	_ = errors.As(classifyHTTPError(http.StatusBadGateway, exact), &providerError)
	if providerError.Message != exact {
		t.Fatalf("a body of exactly 1024 bytes must stay whole")
	}
}

func TestCompleteRejectsInvalidInputsBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	t.Cleanup(server.Close)
	adapter := &Adapter{}
	pool := []*models.Credential{credentialOf("some-key")}

	cases := map[string]struct {
		model       models.ModelId
		credentials []*models.Credential
		config      map[string]any
	}{
		"unparseable model": {"no-slash", pool, configFor(server)},
		"foreign provider":  {"openai/gpt-4", pool, configFor(server)},
		"missing base url":  {customModel, pool, map[string]any{}},
		"empty pool":        {customModel, nil, configFor(server)},
	}
	for name, testCase := range cases {
		if _, err := adapter.Complete(context.Background(), testCase.credentials, chatRequestFor(testCase.model), testCase.config); err == nil {
			t.Errorf("%s: Complete must fail", name)
		}
		if err := adapter.CompleteStream(context.Background(), testCase.credentials, chatRequestFor(testCase.model), io.Discard, testCase.config); err == nil {
			t.Errorf("%s: CompleteStream must fail", name)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid input reached the upstream %d times", requests.Load())
	}
}

func TestCompleteStreamForwardsBodyAndSetsStreamFlag(t *testing.T) {
	t.Parallel()
	var streamFlag any
	var accept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		streamFlag = payload["stream"]
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\"}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	var buffer bytes.Buffer
	if err := (&Adapter{}).CompleteStream(context.Background(), []*models.Credential{credentialOf("some-key")}, chatRequestFor(customModel), &buffer, configFor(server)); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if streamFlag != true {
		t.Errorf("stream flag %v, want true", streamFlag)
	}
	if accept != "text/event-stream" {
		t.Errorf("accept %q", accept)
	}
	if buffer.String() != "data: {\"id\":\"c1\"}\n\ndata: [DONE]\n\n" {
		t.Errorf("forwarded body %q", buffer.String())
	}
}

func TestCompleteStreamStopsFailoverAfterFirstByte(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"partial\"}\n\n")
		w.(http.Flusher).Flush()
		connection, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			connection.Close()
		}
	}))
	t.Cleanup(server.Close)

	var buffer bytes.Buffer
	credentials := []*models.Credential{credentialOf("first-key"), credentialOf("second-key")}
	err := (&Adapter{}).CompleteStream(context.Background(), credentials, chatRequestFor(customModel), &buffer, configFor(server))
	if err == nil {
		t.Fatal("a stream cut after output must fail")
	}
	if requests.Load() != 1 {
		t.Fatalf("upstream requests = %d, want 1: a second key would append another answer", requests.Load())
	}
	if buffer.String() != "data: {\"id\":\"partial\"}\n\n" {
		t.Fatalf("client body %q", buffer.String())
	}
}

func TestCompleteStreamUpstreamErrorWritesNothing(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	var buffer bytes.Buffer
	err := (&Adapter{}).CompleteStream(context.Background(), []*models.Credential{credentialOf("some-key")}, chatRequestFor(customModel), &buffer, configFor(server))
	assertProviderError(t, err, http.StatusTooManyRequests, "rate_limit")
	if buffer.Len() != 0 {
		t.Fatalf("error before the first byte must not write to the client: %q", buffer.String())
	}
}

func TestGetModelInfos(t *testing.T) {
	t.Parallel()
	t.Run("lists ids and skips blanks", func(t *testing.T) {
		t.Parallel()
		var gotAuthorization string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuthorization = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"alpha"},{"id":"  "},{"id":"beta","object":"model"}]}`)
		}))
		t.Cleanup(server.Close)
		infos, err := (&Adapter{}).GetModelInfos(context.Background(), credentialOf("list-key"), configFor(server))
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(infos) != 2 || infos[0].Name != "alpha" || infos[1].Name != "beta" || infos[1].DisplayName != "beta" {
			t.Fatalf("infos: %+v", infos)
		}
		if gotAuthorization != "Bearer list-key" {
			t.Errorf("authorization %q", gotAuthorization)
		}
	})
	t.Run("missing catalog is not an error", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		infos, err := (&Adapter{}).GetModelInfos(context.Background(), nil, configFor(server))
		if err != nil || infos != nil {
			t.Fatalf("404 must yield no models and no error, got %v %v", infos, err)
		}
	})
	t.Run("server error maps to provider error", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(server.Close)
		_, err := (&Adapter{}).GetModelInfos(context.Background(), credentialOf("list-key"), configFor(server))
		assertProviderError(t, err, http.StatusInternalServerError, "server_error")
	})
	t.Run("undecodable body fails", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "not json")
		}))
		t.Cleanup(server.Close)
		if _, err := (&Adapter{}).GetModelInfos(context.Background(), nil, configFor(server)); err == nil {
			t.Fatal("garbage body must fail")
		}
	})
	t.Run("bad configuration fails", func(t *testing.T) {
		t.Parallel()
		if _, err := (&Adapter{}).GetModelInfos(context.Background(), nil, map[string]any{}); err == nil {
			t.Fatal("missing base_url must fail")
		}
	})
}

func TestVideoLifecycleOverTheAdapter(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["model"] != "clip-1" {
				http.Error(w, "wrong model "+payload["model"].(string), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"job-9","status":"pending"}`)
		case r.URL.Path == "/v1/videos/job-9":
			_, _ = io.WriteString(w, `{"id":"job-9","status":"completed"}`)
		case r.URL.Path == "/v1/videos/job-9/content":
			if r.URL.Query().Get("index") != "2" {
				http.Error(w, "wrong index", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("\x00\x00\x00\x18ftypmp42"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	adapter := &Adapter{}
	pool := []*models.Credential{credentialOf("video-key")}
	model := models.ModelId("custom:acme/clip-1")

	submitted, err := adapter.SubmitVideo(context.Background(), pool, &models.VideoGenerationRequest{Model: model, Prompt: "a cat"}, configFor(server))
	if err != nil || submitted.ID != "job-9" || submitted.Status != models.VideoStatusPending {
		t.Fatalf("submit: %+v %v", submitted, err)
	}
	polled, err := adapter.PollVideo(context.Background(), pool, model, "job-9", configFor(server))
	if err != nil || polled.Status != models.VideoStatusCompleted {
		t.Fatalf("poll: %+v %v", polled, err)
	}
	content, err := adapter.VideoContent(context.Background(), pool, model, "job-9", 2, configFor(server))
	if err != nil || content.ContentType != "video/mp4" || content.Body == nil {
		t.Fatalf("content: %+v %v", content, err)
	}
	video, err := io.ReadAll(content.Body)
	_ = content.Body.Close()
	if err != nil || string(video[4:8]) != "ftyp" {
		t.Fatalf("content body: %q %v", video, err)
	}
}

func TestVideoResponsesAreValidated(t *testing.T) {
	t.Parallel()
	respond := func(body string, status int) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		return server
	}
	adapter := &Adapter{}
	pool := []*models.Credential{credentialOf("video-key")}
	model := models.ModelId("custom:acme/clip-1")
	submit := &models.VideoGenerationRequest{Model: model, Prompt: "a cat"}

	if _, err := adapter.SubmitVideo(context.Background(), pool, submit, configFor(respond(`{"status":"pending"}`, 200))); err == nil {
		t.Error("submit without a job id must fail")
	}
	if _, err := adapter.SubmitVideo(context.Background(), pool, submit, configFor(respond(`{"id":"j","status":"bogus"}`, 200))); err == nil {
		t.Error("submit with an unknown status must fail")
	}
	if _, err := adapter.PollVideo(context.Background(), pool, model, "j", configFor(respond(`{"id":"j","status":"bogus"}`, 200))); err == nil {
		t.Error("poll with an unknown status must fail")
	}
	if _, err := adapter.VideoContent(context.Background(), pool, model, "j", 0, configFor(respond("", 200))); err == nil {
		t.Error("empty video must fail")
	}
	_, err := adapter.SubmitVideo(context.Background(), pool, submit, configFor(respond("quota gone", http.StatusPaymentRequired)))
	assertProviderError(t, err, http.StatusPaymentRequired, "payment_required")
}

func TestVideoRejectsForeignAndUnparseableModels(t *testing.T) {
	t.Parallel()
	adapter := &Adapter{}
	pool := []*models.Credential{credentialOf("video-key")}
	config := map[string]any{"base_url": "https://example.test"}
	for _, model := range []models.ModelId{"openai/clip", "bad"} {
		if _, err := adapter.SubmitVideo(context.Background(), pool, &models.VideoGenerationRequest{Model: model}, config); err == nil {
			t.Errorf("SubmitVideo(%q) must fail", model)
		}
		if _, err := adapter.PollVideo(context.Background(), pool, model, "j", config); err == nil {
			t.Errorf("PollVideo(%q) must fail", model)
		}
		if _, err := adapter.VideoContent(context.Background(), pool, model, "j", 0, config); err == nil {
			t.Errorf("VideoContent(%q) must fail", model)
		}
	}
	for _, call := range []func() error{
		func() error {
			_, err := adapter.PollVideo(context.Background(), nil, customModel, "j", config)
			return err
		},
		func() error {
			_, err := adapter.VideoContent(context.Background(), nil, customModel, "j", 0, config)
			return err
		},
		func() error {
			_, err := adapter.SubmitVideo(context.Background(), nil, &models.VideoGenerationRequest{Model: customModel}, config)
			return err
		},
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "no credentials available") {
			t.Errorf("empty pool: got %v", err)
		}
	}
}

func TestListVideoModels(t *testing.T) {
	t.Parallel()
	serve := func(status int, body string) *Client {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		return newClient(server.URL, server.Client().Transport)
	}
	if got, err := serve(404, "").ListVideoModels(context.Background(), "k"); err != nil || got != nil {
		t.Errorf("404: %v %v", got, err)
	}
	if got, err := serve(200, `{"data":null}`).ListVideoModels(context.Background(), "k"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("null data must become an empty non-nil list: %#v %v", got, err)
	}
	if got, err := serve(200, `{"data":[{"id":"clip-1"}]}`).ListVideoModels(context.Background(), "k"); err != nil || len(got) != 1 {
		t.Errorf("one model: %v %v", got, err)
	}
	if _, err := serve(500, "boom").ListVideoModels(context.Background(), "k"); err == nil {
		t.Error("500 must fail")
	}
	if _, err := serve(200, "not json").ListVideoModels(context.Background(), "k"); err == nil {
		t.Error("garbage must fail")
	}
}

func TestAdapterIdentity(t *testing.T) {
	t.Parallel()
	adapter := &Adapter{}
	if adapter.TypeKey() != provider.TypeCustom {
		t.Errorf("type key %q", adapter.TypeKey())
	}
	if adapter.NeedsRefresh(credentialOf("some-key")) {
		t.Error("custom credentials never refresh")
	}
	if _, err := adapter.RefreshCredential(context.Background(), credentialOf("some-key")); !errors.Is(err, provider.ErrNotRefreshable) {
		t.Errorf("refresh: want ErrNotRefreshable, got %v", err)
	}
}

func TestTruncateBody(t *testing.T) {
	t.Parallel()
	if got := truncateBody(strings.Repeat("a", 1000)); len(got) != 1000 {
		t.Errorf("1000 bytes must stay whole, got %d", len(got))
	}
	got := truncateBody(strings.Repeat("a", 1001))
	if !strings.HasSuffix(got, "...[truncated]") || len(got) != 1000+len("...[truncated]") {
		t.Errorf("1001 bytes must truncate, got %d", len(got))
	}
}

func TestAdapterStickyCredentialsAndSessionHeader(t *testing.T) {
	t.Parallel()
	var seenKeys []string
	var seenSessionHeaders []string
	var seenSessionBodyField bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seenKeys = append(seenKeys, authorization)
		seenSessionHeaders = append(seenSessionHeaders, r.Header.Get("X-Session-ID"))
		bodyBytes, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		if json.Unmarshal(bodyBytes, &decoded) == nil {
			if _, exists := decoded["session_id"]; exists {
				seenSessionBodyField = true
			}
		}
		if authorization == "first-key" && len(seenKeys) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limit"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	adapter := &Adapter{}
	credentials := []*models.Credential{credentialOf("first-key"), credentialOf("second-key")}
	request := chatRequestFor(customModel)
	request.SessionID = "explicit-session-9"
	request.NormalizeAliases()

	tracker := dialogue.NewTracker(nil, nil)
	session := tracker.Acquire(context.Background(), request.ClientSessionID, request.Messages)
	ctx := dialogue.WithSession(context.Background(), session)

	if _, err := adapter.Complete(ctx, credentials, request, configFor(server)); err != nil {
		t.Fatalf("first complete: %v", err)
	}
	if seenSessionBodyField {
		t.Fatal("session_id must not leak into custom upstream JSON payload")
	}
	if seenSessionHeaders[0] != session.ID() {
		t.Fatalf("X-Session-ID = %q, want %q", seenSessionHeaders[0], session.ID())
	}

	// Second call starts straight at the winning credential (second-key).
	seenKeys = nil
	if _, err := adapter.Complete(ctx, credentials, request, configFor(server)); err != nil {
		t.Fatalf("second complete: %v", err)
	}
	if len(seenKeys) != 1 || seenKeys[0] != "second-key" {
		t.Fatalf("second call keys = %v, want [second-key]", seenKeys)
	}
}

func TestAdapterReusesUpstreamConnections(t *testing.T) {
	t.Parallel()
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt-upstream"}]}`)
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)
	adapter := &Adapter{}
	t.Cleanup(adapter.sharedDirectTransport().CloseIdleConnections)
	pool := []*models.Credential{credentialOf("some-key")}

	for attempt := range 3 {
		if _, err := adapter.Complete(context.Background(), pool, chatRequestFor(customModel), configFor(server)); err != nil {
			t.Fatalf("complete %d: %v", attempt, err)
		}
		if err := adapter.CompleteStream(context.Background(), pool, chatRequestFor(customModel), io.Discard, configFor(server)); err != nil {
			t.Fatalf("stream %d: %v", attempt, err)
		}
		if _, err := adapter.GetModelInfos(context.Background(), credentialOf("some-key"), configFor(server)); err != nil {
			t.Fatalf("models %d: %v", attempt, err)
		}
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("sequential requests opened %d upstream connections, want 1", got)
	}
}
