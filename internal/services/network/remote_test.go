package network

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

const remoteModelID = models.ModelId("custom:pool/m1")

// remoteTarget is a peer target whose connections reach handler.
func remoteTarget(t *testing.T, handler http.HandlerFunc) Target {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	address := strings.TrimPrefix(server.URL, "http://")
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, address)
	}
	return Target{NetworkID: "net", NodeID: "node", ShareID: "share-1", ProviderID: "custom:pool", client: &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }
func (failingReader) Close() error             { return nil }

func TestClassifyResponse(t *testing.T) {
	makeResponse := func(status int, body string, headers map[string]string) *http.Response {
		response := &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
		for key, value := range headers {
			response.Header.Set(key, value)
		}
		return response
	}
	cases := []struct {
		name         string
		response     *http.Response
		wantContinue bool
		wantStale    bool
		wantMute     time.Duration
		wantCode     string
		wantMessage  string
	}{
		{"rate limit code with retry-after", makeResponse(http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`, map[string]string{"Retry-After": "5"}), true, false, 5 * time.Second, "rate_limit_exceeded", "slow down"},
		{"network busy falls back to type and 1s mute", makeResponse(http.StatusTooManyRequests, `{"error":{"type":"`+apierrors.CodeNetworkBusy+`","message":"busy"}}`, map[string]string{"Retry-After": "0"}), true, false, time.Second, apierrors.CodeNetworkBusy, "busy"},
		{"stale error code", makeResponse(http.StatusBadRequest, `{"error":{"code":"`+apierrors.CodeModelNotFound+`","message":"gone"}}`, nil), true, true, 0, apierrors.CodeModelNotFound, "gone"},
		{"status 402 fallback mute", makeResponse(http.StatusPaymentRequired, "pay up", map[string]string{"Retry-After": "3"}), true, false, 3 * time.Second, "", "pay up"},
		{"status 403 fallback stale", makeResponse(http.StatusForbidden, "", nil), true, true, 0, "", http.StatusText(http.StatusForbidden)},
		{"other 4xx stops", makeResponse(http.StatusBadRequest, "bad input", nil), false, false, 0, "", "bad input"},
		{"5xx retries", makeResponse(http.StatusInternalServerError, "oops", nil), true, false, 0, "", "oops"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			next, err := classifyResponse(testCase.response)
			var providerErr *models.ProviderError
			if !errors.As(err, &providerErr) {
				t.Fatalf("err = %v, want *models.ProviderError", err)
			}
			if next.Continue != testCase.wantContinue || next.Stale != testCase.wantStale || next.Mute != testCase.wantMute {
				t.Fatalf("next = %+v, want continue=%v stale=%v mute=%v", next, testCase.wantContinue, testCase.wantStale, testCase.wantMute)
			}
			if providerErr.Code != testCase.wantCode || providerErr.Message != testCase.wantMessage {
				t.Fatalf("providerErr = %+v, want code=%q message=%q", providerErr, testCase.wantCode, testCase.wantMessage)
			}
		})
	}
	unreadable := &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: failingReader{}}
	next, err := classifyResponse(unreadable)
	var providerErr *models.ProviderError
	if !next.Continue || !next.Path || !errors.As(err, &providerErr) || providerErr.Code != apierrors.CodeTransportError {
		t.Fatalf("unreadable next = %+v err = %v, want continue, path and a transport error", next, err)
	}
}

// The local leg fails over by the same rules as a peer answer.
func TestClassifyLocalErrors(t *testing.T) {
	limited := Classify(&models.ProviderError{StatusCode: http.StatusTooManyRequests, Code: apierrors.CodeRateLimit, Headers: map[string]string{"Retry-After": "7"}})
	if !limited.Continue || limited.Mute != 7*time.Second {
		t.Fatalf("rate limit next = %+v", limited)
	}
	if next := Classify(apierrors.ErrNoCredential); !next.Continue {
		t.Fatalf("no credential next = %+v, want continue", next)
	}
	if next := Classify(apierrors.ErrContextLengthExceeded); next.Continue {
		t.Fatalf("context length next = %+v, want stop", next)
	}
	if next := Classify(&models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError}); !next.Continue {
		t.Fatalf("upstream error next = %+v, want continue", next)
	}
}

func TestSendTransportFailureAndCancel(t *testing.T) {
	target := remoteTarget(t, func(w http.ResponseWriter, _ *http.Request) {
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	_, next, err := RemoteComplete(context.Background(), target, &models.ChatCompletionRequest{Model: remoteModelID})
	if err == nil || !next.Continue {
		t.Fatalf("closed connection next = %+v err = %v, want a failure the pool moves past", next, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := RemoteComplete(canceled, target, &models.ChatCompletionRequest{Model: remoteModelID}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

func TestRemoteJSONEndpoints(t *testing.T) {
	var seenPath, seenShare string
	var seenBody map[string]any
	badJSON := false
	target := remoteTarget(t, func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenShare = r.Header.Get(ShareHeader)
		raw, _ := io.ReadAll(r.Body)
		seenBody = nil
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		if badJSON {
			_, _ = w.Write([]byte(`{not-json`))
			return
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chat-1"}`))
		case "/v1/embeddings":
			_, _ = w.Write([]byte(`{"model":"m1","data":[]}`))
		case "/v1/moderations":
			_, _ = w.Write([]byte(`{"id":"mod-1"}`))
		}
	})
	response, _, err := RemoteComplete(context.Background(), target, &models.ChatCompletionRequest{Model: remoteModelID, Stream: true})
	if err != nil || response.ID != "chat-1" || seenPath != "/v1/chat/completions" || seenShare != "share-1" {
		t.Fatalf("complete: resp=%+v err=%v path=%q share=%q", response, err, seenPath, seenShare)
	}
	if seenBody["model"] != string(remoteModelID) || seenBody["stream"] != nil {
		t.Fatalf("complete forwarded body = %+v, want the same model id and no stream", seenBody)
	}
	embedded, _, err := RemoteEmbed(context.Background(), target, &models.EmbeddingsRequest{Model: remoteModelID})
	if err != nil || embedded.Model != "m1" || seenPath != "/v1/embeddings" || seenBody["encoding_format"] != "float" {
		t.Fatalf("embed = %+v err=%v path=%q body=%+v", embedded, err, seenPath, seenBody)
	}
	moderated, _, err := RemoteModerate(context.Background(), target, &models.ModerationRequest{Model: remoteModelID, Input: []string{"hello"}})
	if err != nil || moderated.ID != "mod-1" || seenPath != "/v1/moderations" {
		t.Fatalf("moderate = %+v err=%v path=%q", moderated, err, seenPath)
	}
	badJSON = true
	if _, next, err := RemoteComplete(context.Background(), target, &models.ChatCompletionRequest{Model: remoteModelID}); err == nil || !next.Continue {
		t.Fatalf("bad JSON next = %+v err = %v", next, err)
	}
}

func TestRemoteCompleteStream(t *testing.T) {
	target := remoteTarget(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: hello\n\n"))
	})
	var buffer bytes.Buffer
	gate := httpkit.NewFirstByteGate(&buffer)
	if _, err := RemoteCompleteStream(context.Background(), target, &models.ChatCompletionRequest{Model: remoteModelID}, gate); err != nil || buffer.String() != "data: hello\n\n" || !gate.Written() {
		t.Fatalf("stream = %q err=%v written=%v", buffer.String(), err, gate.Written())
	}
	limited := remoteTarget(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	buffer.Reset()
	gate = httpkit.NewFirstByteGate(&buffer)
	next, err := RemoteCompleteStream(context.Background(), limited, &models.ChatCompletionRequest{Model: remoteModelID}, gate)
	if err == nil || !next.Continue || next.Mute != 2*time.Second || gate.Written() {
		t.Fatalf("limited stream next = %+v err = %v written=%v", next, err, gate.Written())
	}
}

func TestRemoteImages(t *testing.T) {
	var seenPath string
	var seenFields, seenFiles map[string]string
	badJSON := false
	target := remoteTarget(t, func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if badJSON {
			_, _ = w.Write([]byte(`{broken`))
			return
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			seenFields = map[string]string{}
			for key, values := range r.MultipartForm.Value {
				seenFields[key] = values[0]
			}
			seenFiles = map[string]string{}
			for key, headers := range r.MultipartForm.File {
				seenFiles[key] = headers[0].Filename
			}
		}
		_, _ = w.Write([]byte(`{"created":123}`))
	})
	generated, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, Prompt: "a cat"})
	if err != nil || generated.Created != 123 || seenPath != "/v1/images/generations" {
		t.Fatalf("generate: %+v err=%v path=%q", generated, err, seenPath)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("png"))
	edited, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, Prompt: "edit", ImageB64: encoded, MaskB64: encoded, N: 2, Size: "1024x1024", ResponseFormat: "b64_json"})
	if err != nil || edited.Created != 123 || seenPath != "/v1/images/edits" || seenFields["n"] != "2" || seenFields["model"] != string(remoteModelID) || seenFiles["image"] != "image.png" || seenFiles["mask"] != "mask.png" {
		t.Fatalf("edit: %+v err=%v path=%q fields=%+v files=%+v", edited, err, seenPath, seenFields, seenFiles)
	}
	if _, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, Prompt: "   ", ImageB64: encoded, ImageName: "custom.png"}); err != nil || seenPath != "/v1/images/variations" || seenFiles["image"] != "custom.png" {
		t.Fatalf("variation: err=%v path=%q files=%+v", err, seenPath, seenFiles)
	}
	if _, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, ImageB64: "!!!"}); err == nil {
		t.Fatal("invalid image_b64 must fail")
	}
	if _, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, ImageB64: encoded, MaskB64: "!!!"}); err == nil {
		t.Fatal("invalid mask_b64 must fail")
	}
	badJSON = true
	if _, _, err := RemoteGenerateImage(context.Background(), target, &models.ImageGenerationRequest{Model: remoteModelID, ImageB64: encoded}); err == nil {
		t.Fatal("multipart bad JSON must fail")
	}
}

func TestRemoteAudio(t *testing.T) {
	var seenPath, seenTemperature, seenFileName string
	var seenGranularities []string
	target := remoteTarget(t, func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		if r.URL.Path == "/v1/audio/speech" {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("mp3bytes"))
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		seenGranularities = r.MultipartForm.Value["timestamp_granularities[]"]
		seenTemperature = r.FormValue("temperature")
		if headers := r.MultipartForm.File["file"]; len(headers) > 0 {
			seenFileName = headers[0].Filename
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"hello"}`))
	})
	temperature := 0.5
	transcribed, _, err := RemoteTranscribe(context.Background(), target, &models.TranscriptionRequest{Model: remoteModelID, Task: "translate", Language: "en", Prompt: "context", Temperature: &temperature, TimestampGranularities: []string{"word", "segment"}, ContentType: "audio/wav", File: []byte("wav")})
	if err != nil || transcribed.Text != "hello" || seenPath != "/v1/audio/translations" || seenTemperature != "0.5" || len(seenGranularities) != 2 || seenFileName != "audio" {
		t.Fatalf("transcribe: %+v err=%v path=%q temperature=%q granularities=%+v file=%q", transcribed, err, seenPath, seenTemperature, seenGranularities, seenFileName)
	}
	spoken, _, err := RemoteSpeech(context.Background(), target, &models.SpeechRequest{Model: remoteModelID, Input: "hi"})
	if err != nil || spoken.Format != "mp3" || string(spoken.Audio) != "mp3bytes" {
		t.Fatalf("speech default: %+v err=%v", spoken, err)
	}
	spokenWav, _, err := RemoteSpeech(context.Background(), target, &models.SpeechRequest{Model: remoteModelID, Input: "hi", ResponseFormat: "wav"})
	if err != nil || spokenWav.Format != "wav" {
		t.Fatalf("speech wav: %+v err=%v", spokenWav, err)
	}
}

func TestRemoteVideo(t *testing.T) {
	var seenPrevious, seenPollPath, seenContentQuery string
	badPollJSON := false
	target := remoteTarget(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
			var payload models.VideoGenerationRequest
			_ = json.NewDecoder(r.Body).Decode(&payload)
			seenPrevious = payload.PreviousJobID
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"job-1","status":"queued"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content"):
			seenContentQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("mp4bytes"))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/videos/"):
			seenPollPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			if badPollJSON {
				_, _ = w.Write([]byte(`{bad`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"job-1","status":"completed"}`))
		}
	})
	submitted, _, err := RemoteSubmitVideo(context.Background(), target, &models.VideoGenerationRequest{Model: remoteModelID, Prompt: "waves", PreviousJobID: "job-0"})
	if err != nil || submitted.ID != "job-1" || seenPrevious != "job-0" {
		t.Fatalf("submit: %+v err=%v previous=%q", submitted, err, seenPrevious)
	}
	polled, _, err := RemotePollVideo(context.Background(), target, "job-1")
	if err != nil || polled.Status != "completed" || seenPollPath != "/v1/videos/job-1" {
		t.Fatalf("poll: %+v err=%v path=%q", polled, err, seenPollPath)
	}
	badPollJSON = true
	if _, _, err := RemotePollVideo(context.Background(), target, "job-1"); err == nil {
		t.Fatal("poll bad JSON must fail")
	}
	content, _, err := RemoteVideoContent(context.Background(), target, "job-1", 2)
	if err != nil || string(content.Video) != "mp4bytes" || content.ContentType != "video/mp4" || seenContentQuery != "index="+strconv.Itoa(2) {
		t.Fatalf("content: %+v err=%v query=%q", content, err, seenContentQuery)
	}
}
