package luaplugin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const transcribePluginSource = `--- @plugin Transcribe Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @description Transcribe test plugin
--- @allow_host example.com

llm_router.register("stt-type", {
  complete = function(ctx, request)
    return {
      id = "chatcmpl-stt",
      object = "chat.completion",
      created = 1700000000,
      model = request.model,
      choices = {
        { index = 0, message = { role = "assistant", content = "hi" }, finish_reason = "stop" },
      },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }
  end,

  transcribe = function(ctx, request)
    -- Echo request fields back through the response for assertions.
    local echoed = request.file .. "|" .. request.file_name .. "|" .. request.content_type
      .. "|" .. tostring(request.needs_segments) .. "|" .. (request.language or "")
    return {
      text = echoed,
      language = "en",
      duration = 1.5,
      segments = {
        { id = 0, start = 0.0, ["end"] = 1.5, text = "hello world" },
      },
    }
  end,
})
`

func TestTranscribe_Success(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(transcribePluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if !service.HasHandler("stt-type", "transcribe") {
		t.Fatal("transcribe handler must be registered")
	}
	response, err := service.Transcribe(context.Background(), testMetadata("stt-type",
		&models.Credential{ID: "c1", Data: map[string]any{"api_key": "k"}}, "stt-type/whisper-large-v3", nil),
		&models.TranscriptionRequest{
			Model:          "stt-type/whisper-large-v3",
			File:           []byte("FAKEAUDIO\x00\x01\x02"),
			FileName:       "clip.wav",
			ContentType:    "audio/wav",
			Language:       "en",
			ResponseFormat: "srt",
		})
	if err != nil {
		t.Fatalf("transcribe: %v", err)
	}
	want := "FAKEAUDIO\x00\x01\x02|clip.wav|audio/wav|true|en"
	if response.Text != want {
		t.Fatalf("echo: got %q want %q", response.Text, want)
	}
	if response.Language != "en" || response.Duration != 1.5 {
		t.Fatalf("metadata: %+v", response)
	}
	if len(response.Segments) != 1 || response.Segments[0].Text != "hello world" || response.Segments[0].End != 1.5 {
		t.Fatalf("segments: %+v", response.Segments)
	}
}

func TestTranscribe_HandlerNotFound(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(testPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Transcribe(context.Background(), testMetadata("test-type",
		&models.Credential{ID: "c1"}, "test-type/model-a", nil),
		&models.TranscriptionRequest{Model: "test-type/model-a", File: []byte("x"), FileName: "a.wav"})
	if !errors.Is(err, ErrHandlerNotFound) {
		t.Fatalf("expected ErrHandlerNotFound, got %v", err)
	}
}

func TestTranscribe_ContractError(t *testing.T) {
	service := setupService(t)
	src := strings.Replace(transcribePluginSource, `local echoed = request.file`,
		`do return nil, { message = "slow down", code = "rate_limit", status = 429 } end
    local echoed = request.file`, 1)
	src = strings.Replace(src, "Transcribe Plugin", "Transcribe Err", 1)
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Transcribe(context.Background(), testMetadata("stt-type",
		&models.Credential{ID: "c1"}, "stt-type/m", nil),
		&models.TranscriptionRequest{Model: "stt-type/m", File: []byte("x"), FileName: "a.wav"})
	perr, ok := err.(*models.ProviderError)
	if !ok || perr.Code != "rate_limit" || perr.StatusCode != 429 {
		t.Fatalf("expected terminal rate_limit ProviderError, got %T (%v)", err, err)
	}
}

func TestMultipartHelper(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin Multipart Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @description Multipart test plugin
--- @allow_host example.com

llm_router.register("mp-type", {
  complete = function(ctx, request)
    return {
      id = "x", object = "chat.completion", created = 1, model = request.model,
      choices = { { index = 0, message = { role = "assistant", content = "hi" }, finish_reason = "stop" } },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }
  end,

  transcribe = function(ctx, request)
    local body, ctype = llm_router.multipart({
      { name = "model", value = "whisper-large-v3" },
      { name = "file", filename = request.file_name, content_type = request.content_type, data = request.file },
      { name = "language", value = "en" },
    })
    return { text = body, language = ctype }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	response, err := service.Transcribe(context.Background(), testMetadata("mp-type",
		&models.Credential{ID: "c1"}, "mp-type/m", nil),
		&models.TranscriptionRequest{
			Model: "mp-type/m", File: []byte("BINARY\x00\x01\x02"), FileName: "a.wav", ContentType: "audio/wav",
		})
	if err != nil {
		t.Fatalf("transcribe: %v", err)
	}
	ctype := response.Language
	if !strings.HasPrefix(ctype, "multipart/form-data; boundary=") {
		t.Fatalf("content type: %q", ctype)
	}
	boundary := strings.TrimPrefix(ctype, "multipart/form-data; boundary=")
	body := response.Text
	for _, want := range []string{
		"\r\n--" + boundary + "\r\n",
		`Content-Disposition: form-data; name="model"` + "\r\n\r\nwhisper-large-v3",
		`Content-Disposition: form-data; name="file"; filename="a.wav"` + "\r\n" + `Content-Type: audio/wav` + "\r\n\r\nBINARY\x00\x01\x02",
		`name="language"` + "\r\n\r\nen",
		"\r\n--" + boundary + "--\r\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q\nbody: %q", want, body)
		}
	}
}

func TestMultipartHelperValidation(t *testing.T) {
	service := setupService(t)
	src := `--- @plugin Multipart Bad Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @description Multipart validation test
--- @allow_host example.com

llm_router.register("mpbad-type", {
  complete = function(ctx, request)
    return {
      id = "x", object = "chat.completion", created = 1, model = request.model,
      choices = { { index = 0, message = { role = "assistant", content = "hi" }, finish_reason = "stop" } },
      usage = { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 },
    }
  end,

  transcribe = function(ctx, request)
    local body, ctype = llm_router.multipart({ { value = "no name" } })
    return { text = body }
  end,
})
`
	if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, err := service.Transcribe(context.Background(), testMetadata("mpbad-type",
		&models.Credential{ID: "c1"}, "mpbad-type/m", nil),
		&models.TranscriptionRequest{Model: "mpbad-type/m", File: []byte("x"), FileName: "a.wav"})
	var ierr *models.PluginInternalError
	if !errors.As(err, &ierr) {
		t.Fatalf("expected PluginInternalError, got %T (%v)", err, err)
	}
	if !strings.Contains(ierr.Cause, "name is required") {
		t.Fatalf("cause: %q", ierr.Cause)
	}
}
