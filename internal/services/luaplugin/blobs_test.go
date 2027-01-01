package luaplugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
)

func newTestLuaWithBlobs(t *testing.T, source string, fetchEnabled bool, maxUpload int64, transport http.RoundTripper) (*Service, *blobstore.Store) {
	t.Helper()
	dir := t.TempDir()
	database, err := db.OpenSQLite(context.Background(), dir+"/main.sqlite3", dir+"/cache.sqlite3", dir+"/events.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	store, err := blobstore.New(blobstore.Config{Dir: dir + "/blobs"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	service, err := New(database, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	service.SetBlobStore(store)
	service.SetFetchRemoteURLs(func(context.Context) (bool, error) { return fetchEnabled, nil })
	service.SetMaxUploadBytes(func(context.Context) (int64, error) { return maxUpload, nil })
	if transport != nil {
		service.SetMockTransport(transport)
	}
	if _, err := service.Install(context.Background(), InstallRequest{Source: []byte(source), Origin: PluginOrigin{Manual: true}}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	return service, store
}

func TestBlobHandlesZeroCopyStreamingAndCleanup(t *testing.T) {
	const pluginSource = `
local plugin = require("plugin")
plugin.manifest { id = "test/blobs", name = "Blobs", version = "1.0.0", api = "3.1", hosts = { "upload.example" } }
plugin.provider("blobs", {
  media = "handles",
  models = { { name = "m", input_modalities = { "text", "image", "video", "audio", "file" } } },
  chat = function(ctx, request, reply)
    local part = request.messages[1].content[1]
    local blob = part.blob
    local put = ctx.http:put("https://upload.example/object", { body = blob })
    local mp = ctx.http:post("https://upload.example/multipart", {
      multipart = {
        { name = "kind", value = "video" },
        { name = "file", blob = blob, filename = "clip.mp4" },
      },
    })
    reply:usage {
      input_tokens = 120,
      output_tokens = 10,
      image_input_tokens = 40,
      video_input_tokens = 50,
      file_input_tokens = 10,
      image_output_tokens = 2,
    }
    reply:text(blob.sha256 .. ":" .. tostring(put.status) .. ":" .. tostring(mp.status))
    reply:finish("stop")
  end,
})
`
	// 6 MiB payload spills to disk (> 4 MiB RAM threshold) while staying outside Lua heap.
	payload := bytes.Repeat([]byte("QWEN-BLOB-DATA!!"), (6<<20)/16)
	wantHashBytes := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(wantHashBytes[:])

	var putLen int64
	var putType string
	var putBody []byte
	var mpBody []byte
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if req.Method == http.MethodPut {
			putLen = req.ContentLength
			putType = req.Header.Get("Content-Type")
			putBody = data
		} else {
			mpBody = data
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/plain"}},
			Body:       io.NopCloser(strings.NewReader("ok")),
			Request:    req,
		}, nil
	})

	service, store := newTestLuaWithBlobs(t, pluginSource, false, 32<<20, transport)
	request := &models.ChatCompletionRequest{
		Model: "blobs/m",
		Messages: []models.ChatMessage{{
			Role: "user",
			ContentParts: []models.ChatMessageContentPart{{
				Type:     "video_url",
				VideoURL: &models.ChatMessageVideoURL{URL: "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(payload)},
			}},
		}},
	}
	response, err := service.Complete(context.Background(), HandlerMeta{ProviderID: "blobs", TypeKey: "blobs", Model: "blobs/m"}, request)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if putLen != int64(len(payload)) || putType != "video/mp4" || !bytes.Equal(putBody, payload) {
		t.Fatalf("PUT mismatch: len=%d want=%d type=%q bodyEqual=%v", putLen, len(payload), putType, bytes.Equal(putBody, payload))
	}
	if !bytes.Contains(mpBody, []byte(`filename="clip.mp4"`)) || !bytes.Contains(mpBody, payload[:1024]) {
		t.Fatalf("multipart stream missing expected fields or payload")
	}
	if got := response.Choices[0].Message.Content; got != wantHash+":200:200" {
		t.Fatalf("unexpected reply: %q", got)
	}
	if d := response.Usage.PromptTokensDetails; d == nil || d.ImageTokens != 40 || d.VideoTokens != 50 || d.FileTokens != 10 {
		t.Fatalf("prompt details mismatch: %+v", d)
	}
	if d := response.Usage.CompletionTokensDetails; d == nil || d.ImageTokens != 2 {
		t.Fatalf("completion details mismatch: %+v", d)
	}
	if stats := store.Stats(); stats.Count != 0 || stats.TempFiles != 0 || stats.DiskBytes != 0 {
		t.Fatalf("expected all blobs cleaned after invocation, got %+v", stats)
	}
}

func TestBlobsFetchGateAndLimit(t *testing.T) {
	const pluginSource = `
local plugin = require("plugin")
plugin.manifest { id = "test/fetch", name = "Fetch", version = "1.0.0", api = "3.1", hosts = { "api.example" } }
plugin.provider("fetch", {
  media = "handles",
  models = { { name = "m" } },
  chat = function(ctx, request, reply)
    local blob = ctx.blobs:fetch("https://cdn.other.example/file.bin")
    reply:text(tostring(blob.size) .. ":" .. blob.mime_type)
    reply:finish("stop")
  end,
})
`
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/octet-stream"}},
			Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), 16))),
			Request:    req,
		}, nil
	})

	disabledService, _ := newTestLuaWithBlobs(t, pluginSource, false, 1024, transport)
	req := &models.ChatCompletionRequest{Model: "fetch/m", Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}
	if _, err := disabledService.Complete(context.Background(), HandlerMeta{ProviderID: "fetch", TypeKey: "fetch", Model: "fetch/m"}, req); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled remote fetch error, got %v", err)
	}

	enabledService, store := newTestLuaWithBlobs(t, pluginSource, true, 1024, transport)
	resp, err := enabledService.Complete(context.Background(), HandlerMeta{ProviderID: "fetch", TypeKey: "fetch", Model: "fetch/m"}, req)
	if err != nil {
		t.Fatalf("expected fetch to succeed: %v", err)
	}
	if resp.Choices[0].Message.Content != "16:application/octet-stream" {
		t.Fatalf("unexpected reply: %q", resp.Choices[0].Message.Content)
	}
	if stats := store.Stats(); stats.Count != 0 {
		t.Fatalf("expected fetched blob cleaned, got %+v", stats)
	}
}
