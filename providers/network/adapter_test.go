package network

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	networkservice "github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

type adapterFixture struct {
	adapter          *Adapter
	service          *networkservice.Service
	networkID        string
	networkProvider  string
	sharedProviderID string
	shareID          string
	nodeID           string
}

func setupAdapterFixture(t *testing.T, handler http.HandlerFunc) *adapterFixture {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providers := provider.NewGorm(database)
	providers.RegisterGoAdapter(&generic.Adapter{})
	credentials := credential.NewGorm(database, providers)
	modelInfo := modelinfo.NewGorm(database, providers, credentials, time.Hour)
	service := networkservice.New(networkservice.Dependencies{
		Database:      database,
		Providers:     providers,
		Credentials:   credentials,
		ModelInfo:     modelInfo,
		RouterVersion: "test",
	})
	if handler != nil {
		service.SetPeerHandler(handler)
	}
	if err := service.Start(ctx); err != nil {
		t.Fatalf("start network service: %v", err)
	}
	t.Cleanup(service.Stop)

	created, err := service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	instance, err := providers.Create(ctx, provider.CreateOptions{
		Name:    "pool",
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://upstream.example/v1"},
	})
	if err != nil {
		t.Fatalf("create shared provider: %v", err)
	}
	if _, err := credentials.Add(ctx, credential.AddOptions{
		ProviderID: instance.ID,
		Label:      "key",
		Data:       map[string]any{"api_key": "sk-test-0123456789abcdef0123"},
	}); err != nil {
		t.Fatalf("add credential: %v", err)
	}
	if err := modelInfo.PutSnapshot(ctx, instance.ID, []models.ModelInfo{{Name: "m1"}}, util.Now()); err != nil {
		t.Fatalf("put snapshot: %v", err)
	}
	share, err := service.CreateShare(ctx, created.ID, models.NetworkShareInput{
		ProviderID:     instance.ID,
		AllModels:      true,
		AllCredentials: true,
	})
	if err != nil {
		t.Fatalf("create share: %v", err)
	}
	testutil.Eventually(t, 10*time.Second, func() bool {
		listed, listErr := service.Models(created.ID)
		return listErr == nil && len(listed) == 1
	}, "network offer published")

	return &adapterFixture{
		adapter:          New(service),
		service:          service,
		networkID:        created.ID,
		networkProvider:  created.ProviderID,
		sharedProviderID: instance.ID,
		shareID:          share.ID,
		nodeID:           created.NodeID,
	}
}

func (f *adapterFixture) modelID(name string) models.ModelId {
	return models.ModelId(f.networkProvider + "/" + f.sharedProviderID + "/" + name)
}

func TestAdapterMetadataAndCredentialRefusal(t *testing.T) {
	fixture := setupAdapterFixture(t, nil)
	if fixture.adapter.TypeKey() != provider.TypeNetwork {
		t.Fatalf("TypeKey = %q, want %q", fixture.adapter.TypeKey(), provider.TypeNetwork)
	}
	if err := fixture.adapter.ValidateCredentials(map[string]any{"api_key": "x"}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("ValidateCredentials = %v, want ErrInvalidInput", err)
	}
	if fixture.adapter.NeedsRefresh(&models.Credential{}) {
		t.Fatal("NeedsRefresh = true, want false")
	}
	if _, err := fixture.adapter.RefreshCredential(context.Background(), &models.Credential{}); !errors.Is(err, provider.ErrNotRefreshable) {
		t.Fatalf("RefreshCredential = %v, want ErrNotRefreshable", err)
	}
}

func TestAdapterGetModelInfos(t *testing.T) {
	fixture := setupAdapterFixture(t, nil)
	if _, err := fixture.adapter.GetModelInfos(context.Background(), nil, map[string]any{}); err == nil {
		t.Fatal("missing network_id must fail")
	}
	if _, err := fixture.adapter.GetModelInfos(context.Background(), nil, map[string]any{provider.NetworkIDSettingKey: ""}); err == nil {
		t.Fatal("empty network_id must fail")
	}
	infos, err := fixture.adapter.GetModelInfos(context.Background(), nil, map[string]any{provider.NetworkIDSettingKey: fixture.networkID})
	if err != nil {
		t.Fatalf("GetModelInfos: %v", err)
	}
	want := fixture.sharedProviderID + "/m1"
	if len(infos) != 1 || infos[0].Name != want {
		t.Fatalf("infos = %+v, want [%s]", infos, want)
	}
}

func TestParseModelAndVideoJob(t *testing.T) {
	parsed, err := parseModel("network:lab/custom:pool/m1")
	if err != nil {
		t.Fatalf("parseModel valid: %v", err)
	}
	if parsed.providerID != "network:lab" || parsed.catalogKey != "custom:pool" || parsed.modelName != "m1" {
		t.Fatalf("parsed = %+v", parsed)
	}
	for _, invalid := range []models.ModelId{"bad", "network:lab/noslash", "network:lab//m1", "network:lab/custom:pool/"} {
		if _, err := parseModel(invalid); err == nil {
			t.Errorf("parseModel(%q) succeeded, want error", invalid)
		}
	}

	encoded := (videoJob{nodeID: "n1", shareID: "s1", jobID: "j1"}).encode()
	if encoded != "n1~s1~j1" {
		t.Fatalf("encoded = %q", encoded)
	}
	decoded, ok := decodeVideoJob(encoded)
	if !ok || decoded.nodeID != "n1" || decoded.shareID != "s1" || decoded.jobID != "j1" {
		t.Fatalf("decoded = %+v (ok=%v)", decoded, ok)
	}
	for _, invalid := range []string{"", "n1~s1", "~s1~j1", "n1~~j1", "n1~s1~"} {
		if _, ok := decodeVideoJob(invalid); ok {
			t.Errorf("decodeVideoJob(%q) = true, want false", invalid)
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }
func (failingReader) Close() error             { return nil }

func TestClassifyAndSend(t *testing.T) {
	t.Run("classify error envelopes and statuses", func(t *testing.T) {
		makeResponse := func(status int, body string, headers map[string]string) *http.Response {
			response := &http.Response{
				StatusCode: status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}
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
			{
				name:         "rate limit code with retry-after",
				response:     makeResponse(http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`, map[string]string{"Retry-After": "5"}),
				wantContinue: true,
				wantMute:     5 * time.Second,
				wantCode:     "rate_limit_exceeded",
				wantMessage:  "slow down",
			},
			{
				name:         "network busy falls back to type and 1s mute",
				response:     makeResponse(http.StatusTooManyRequests, `{"error":{"type":"`+apierrors.CodeNetworkBusy+`","message":"busy"}}`, map[string]string{"Retry-After": "0"}),
				wantContinue: true,
				wantMute:     time.Second,
				wantCode:     apierrors.CodeNetworkBusy,
				wantMessage:  "busy",
			},
			{
				name:         "stale error code",
				response:     makeResponse(http.StatusBadRequest, `{"error":{"code":"`+apierrors.CodeModelNotFound+`","message":"gone"}}`, nil),
				wantContinue: true,
				wantStale:    true,
				wantCode:     apierrors.CodeModelNotFound,
				wantMessage:  "gone",
			},
			{
				name:         "status 402 fallback mute",
				response:     makeResponse(http.StatusPaymentRequired, "pay up", map[string]string{"Retry-After": "3"}),
				wantContinue: true,
				wantMute:     3 * time.Second,
				wantMessage:  "pay up",
			},
			{
				name:         "status 403 fallback stale",
				response:     makeResponse(http.StatusForbidden, "", nil),
				wantContinue: true,
				wantStale:    true,
				wantMessage:  http.StatusText(http.StatusForbidden),
			},
			{
				name:         "other 4xx stops",
				response:     makeResponse(http.StatusBadRequest, "bad input", nil),
				wantContinue: false,
				wantMessage:  "bad input",
			},
			{
				name:         "5xx retries",
				response:     makeResponse(http.StatusInternalServerError, "oops", nil),
				wantContinue: true,
				wantMessage:  "oops",
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				next, err := classify(testCase.response)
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
		next, err := classify(unreadable)
		if !next.Continue || !next.Path {
			t.Fatalf("unreadable next = %+v, want continue+path", next)
		}
		var providerErr *models.ProviderError
		if !errors.As(err, &providerErr) || providerErr.Code != apierrors.CodeTransportError {
			t.Fatalf("unreadable err = %v, want transport error", err)
		}
	})

	t.Run("send transport and context cancel via adapter", func(t *testing.T) {
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if hijacker, ok := w.(http.Hijacker); ok {
				conn, _, err := hijacker.Hijack()
				if err == nil {
					conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		})
		_, err := fixture.adapter.Complete(context.Background(), nil, &models.ChatCompletionRequest{Model: fixture.modelID("m1")}, nil)
		if err == nil {
			t.Fatal("expected transport/peer error on closed connection")
		}
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = fixture.adapter.Complete(canceledCtx, nil, &models.ChatCompletionRequest{Model: fixture.modelID("m1")}, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
		}
	})
}

func TestAdapterEndpoints(t *testing.T) {
	t.Run("complete, embed, moderate, bad json", func(t *testing.T) {
		var seenPath string
		var seenShare string
		var seenBody map[string]any
		badJSON := false
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
			seenPath = r.URL.Path
			seenShare = r.Header.Get(networkservice.ShareHeader)
			raw, _ := io.ReadAll(r.Body)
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

		response, err := fixture.adapter.Complete(context.Background(), nil, &models.ChatCompletionRequest{
			Model:  fixture.modelID("m1"),
			Stream: true,
		}, nil)
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if response.ID != "chat-1" || seenPath != "/v1/chat/completions" || seenShare != fixture.shareID {
			t.Fatalf("Complete unexpected: resp=%+v path=%q share=%q", response, seenPath, seenShare)
		}
		if seenBody["model"] != fixture.sharedProviderID+"/m1" || seenBody["stream"] != nil {
			t.Fatalf("Complete forwarded body = %+v", seenBody)
		}

		embedResp, err := fixture.adapter.Embed(context.Background(), nil, &models.EmbeddingsRequest{
			Model: fixture.modelID("m1"),
		}, nil)
		if err != nil || embedResp.Model != "m1" || seenPath != "/v1/embeddings" || seenBody["encoding_format"] != "float" {
			t.Fatalf("Embed = %+v, err=%v, path=%q, body=%+v", embedResp, err, seenPath, seenBody)
		}

		modResp, err := fixture.adapter.Moderate(context.Background(), nil, &models.ModerationRequest{
			Model: fixture.modelID("m1"),
			Input: []string{"hello"},
		}, nil)
		if err != nil || modResp.ID != "mod-1" || seenPath != "/v1/moderations" {
			t.Fatalf("Moderate = %+v, err=%v, path=%q", modResp, err, seenPath)
		}

		badJSON = true
		if _, err := fixture.adapter.Complete(context.Background(), nil, &models.ChatCompletionRequest{Model: fixture.modelID("m1")}, nil); err == nil {
			t.Fatal("bad JSON should fail")
		}
	})

	t.Run("complete stream", func(t *testing.T) {
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: hello\n\n"))
		})
		var buffer bytes.Buffer
		err := fixture.adapter.CompleteStream(context.Background(), nil, &models.ChatCompletionRequest{Model: fixture.modelID("m1")}, &buffer, nil)
		if err != nil || buffer.String() != "data: hello\n\n" {
			t.Fatalf("CompleteStream = %q, err=%v", buffer.String(), err)
		}
	})

	t.Run("generate image json, edit, variation, errors", func(t *testing.T) {
		var seenPath string
		var seenFields map[string]string
		var seenFiles map[string]string
		badJSON := false
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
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
					if len(values) > 0 {
						seenFields[key] = values[0]
					}
				}
				seenFiles = map[string]string{}
				for key, headers := range r.MultipartForm.File {
					if len(headers) > 0 {
						seenFiles[key] = headers[0].Filename
					}
				}
			}
			_, _ = w.Write([]byte(`{"created":123}`))
		})

		gen, err := fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:  fixture.modelID("m1"),
			Prompt: "a cat",
		}, nil)
		if err != nil || gen.Created != 123 || seenPath != "/v1/images/generations" {
			t.Fatalf("GenerateImage json: %+v err=%v path=%q", gen, err, seenPath)
		}

		encoded := base64.StdEncoding.EncodeToString([]byte("png"))
		edit, err := fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:          fixture.modelID("m1"),
			Prompt:         "edit",
			ImageB64:       encoded,
			MaskB64:        encoded,
			N:              2,
			Size:           "1024x1024",
			ResponseFormat: "b64_json",
		}, nil)
		if err != nil || edit.Created != 123 || seenPath != "/v1/images/edits" {
			t.Fatalf("GenerateImage edit: %+v err=%v path=%q", edit, err, seenPath)
		}
		if seenFields["n"] != "2" || seenFiles["image"] != "image.png" || seenFiles["mask"] != "mask.png" {
			t.Fatalf("edit multipart fields=%+v files=%+v", seenFields, seenFiles)
		}

		_, err = fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:     fixture.modelID("m1"),
			Prompt:    "   ",
			ImageB64:  encoded,
			ImageName: "custom.png",
		}, nil)
		if err != nil || seenPath != "/v1/images/variations" || seenFiles["image"] != "custom.png" {
			t.Fatalf("GenerateImage variation: err=%v path=%q files=%+v", err, seenPath, seenFiles)
		}

		if _, err := fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:    fixture.modelID("m1"),
			ImageB64: "!!!",
		}, nil); err == nil {
			t.Fatal("invalid image_b64 must fail")
		}
		if _, err := fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:    fixture.modelID("m1"),
			ImageB64: encoded,
			MaskB64:  "!!!",
		}, nil); err == nil {
			t.Fatal("invalid mask_b64 must fail")
		}

		badJSON = true
		if _, err := fixture.adapter.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{
			Model:    fixture.modelID("m1"),
			ImageB64: encoded,
		}, nil); err == nil {
			t.Fatal("multipart bad JSON must fail")
		}
	})

	t.Run("transcribe and speech", func(t *testing.T) {
		var seenPath string
		var seenGranularities []string
		var seenTemp string
		var seenFileName string
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
			seenPath = r.URL.Path
			if r.URL.Path == "/v1/audio/speech" {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write([]byte("mp3bytes"))
				return
			}
			_ = r.ParseMultipartForm(1 << 20)
			seenGranularities = r.MultipartForm.Value["timestamp_granularities[]"]
			seenTemp = r.FormValue("temperature")
			if headers := r.MultipartForm.File["file"]; len(headers) > 0 {
				seenFileName = headers[0].Filename
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"hello"}`))
		})

		temp := 0.5
		tr, err := fixture.adapter.Transcribe(context.Background(), nil, &models.TranscriptionRequest{
			Model:                  fixture.modelID("m1"),
			Task:                   "translate",
			Language:               "en",
			Prompt:                 "context",
			Temperature:            &temp,
			TimestampGranularities: []string{"word", "segment"},
			ContentType:            "audio/wav",
			File:                   []byte("wav"),
		}, nil)
		if err != nil || tr.Text != "hello" || seenPath != "/v1/audio/translations" {
			t.Fatalf("Transcribe: %+v err=%v path=%q", tr, err, seenPath)
		}
		if seenTemp != "0.5" || len(seenGranularities) != 2 || seenFileName != "audio" {
			t.Fatalf("Transcribe form: temp=%q gran=%+v file=%q", seenTemp, seenGranularities, seenFileName)
		}

		speechDefault, err := fixture.adapter.Speech(context.Background(), nil, &models.SpeechRequest{
			Model: fixture.modelID("m1"),
			Input: "hi",
		}, nil)
		if err != nil || speechDefault.Format != "mp3" || string(speechDefault.Audio) != "mp3bytes" {
			t.Fatalf("Speech default: %+v err=%v", speechDefault, err)
		}
		speechWav, err := fixture.adapter.Speech(context.Background(), nil, &models.SpeechRequest{
			Model:          fixture.modelID("m1"),
			Input:          "hi",
			ResponseFormat: "wav",
		}, nil)
		if err != nil || speechWav.Format != "wav" {
			t.Fatalf("Speech wav: %+v err=%v", speechWav, err)
		}
	})

	t.Run("video submit, poll, content", func(t *testing.T) {
		var seenPrevious string
		var seenPollPath string
		var seenContentQuery string
		badPollJSON := false
		fixture := setupAdapterFixture(t, func(w http.ResponseWriter, r *http.Request) {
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

		submitted, err := fixture.adapter.SubmitVideo(context.Background(), nil, &models.VideoGenerationRequest{
			Model:  fixture.modelID("m1"),
			Prompt: "waves",
		}, nil)
		if err != nil {
			t.Fatalf("SubmitVideo: %v", err)
		}
		wantEncoded := fixture.nodeID + "~" + fixture.shareID + "~job-1"
		if submitted.ID != wantEncoded {
			t.Fatalf("submitted.ID = %q, want %q", submitted.ID, wantEncoded)
		}

		continued, err := fixture.adapter.SubmitVideo(context.Background(), nil, &models.VideoGenerationRequest{
			Model:         fixture.modelID("m1"),
			Prompt:        "more",
			PreviousJobID: wantEncoded,
		}, nil)
		if err != nil || seenPrevious != "job-1" || continued.ID != wantEncoded {
			t.Fatalf("SubmitVideo continuation: %+v err=%v seenPrevious=%q", continued, err, seenPrevious)
		}

		polled, err := fixture.adapter.PollVideo(context.Background(), nil, fixture.modelID("m1"), wantEncoded, nil)
		if err != nil || polled.ID != wantEncoded || seenPollPath != "/v1/videos/job-1" {
			t.Fatalf("PollVideo: %+v err=%v path=%q", polled, err, seenPollPath)
		}

		if _, err := fixture.adapter.PollVideo(context.Background(), nil, fixture.modelID("m1"), "bad-id", nil); err == nil {
			t.Fatal("PollVideo invalid job id must fail")
		}
		badPollJSON = true
		if _, err := fixture.adapter.PollVideo(context.Background(), nil, fixture.modelID("m1"), wantEncoded, nil); err == nil {
			t.Fatal("PollVideo bad JSON must fail")
		}

		content, err := fixture.adapter.VideoContent(context.Background(), nil, fixture.modelID("m1"), wantEncoded, 2, nil)
		if err != nil || string(content.Video) != "mp4bytes" || content.ContentType != "video/mp4" || seenContentQuery != "index="+strconv.Itoa(2) {
			t.Fatalf("VideoContent: %+v err=%v query=%q", content, err, seenContentQuery)
		}
		if _, err := fixture.adapter.VideoContent(context.Background(), nil, fixture.modelID("m1"), "bad-id", 0, nil); err == nil {
			t.Fatal("VideoContent invalid job id must fail")
		}
	})
}
