package luaplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestSanitizeUploadName(t *testing.T) {
	name, err := sanitizeUploadName("model.gguf")
	if err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	if name != "model.gguf" {
		t.Fatalf("name = %q", name)
	}
	for _, bad := range []string{"", ".", "..", `..\secret\model.gguf`, "../model.gguf", "dir/model.gguf", "/tmp/model.gguf"} {
		if _, err := sanitizeUploadName(bad); err == nil {
			t.Fatalf("expected %q to fail", bad)
		}
	}
}

func TestAcceptsUpload(t *testing.T) {
	if !acceptsUpload("Qwen.GGUF", []string{".gguf"}) {
		t.Fatal("expected .gguf to match")
	}
	if acceptsUpload("notes.txt", []string{".gguf"}) {
		t.Fatal("expected .txt to fail")
	}
}

func TestUploadMaxSize(t *testing.T) {
	if got := uploadMaxSize(map[string]any{"max_size": "1GiB"}); got != 1<<30 {
		t.Fatalf("max size = %d", got)
	}
	if got := uploadMaxSize(map[string]any{}); got != 0 {
		t.Fatalf("missing max size = %d", got)
	}
}

func TestValidUploadPath(t *testing.T) {
	if !validUploadPath("/uploads") {
		t.Fatal("expected /uploads to pass")
	}
	for _, bad := range []string{"", "/", "uploads", "/uploads/", "/uploads/../etc", "/foo/../../etc", "//uploads"} {
		if validUploadPath(bad) {
			t.Fatalf("expected %q to fail", bad)
		}
	}
}

func TestSessionUploadKeepsIdleAlive(t *testing.T) {
	session := &viewSession{lastActive: time.Now().Add(-sessionIdleTimeout - time.Second), streamGone: time.Now()}
	if !session.expired(time.Now()) {
		t.Fatal("idle session should expire")
	}
	session.uploads = 1
	session.lastActive = time.Now().Add(-sessionIdleTimeout - time.Second)
	if session.expired(time.Now()) {
		t.Fatal("session with an upload in flight must stay open")
	}
}

const uploadPlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest {
  id = "test/upload",
  name = "Upload",
  version = "1.0.0",
  api = "3.0",
  hosts = { "example.com" },
  docker = {
    images = { box = "ghcr.io/example/box@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "64MiB", cpu = 1 },
  },
}

local other = ui.view("other", {
  init = function() return { page = "other" } end,
  render = function(view) return ui.text(view.state.page) end,
})

local store = ui.view("store", {
  init = function() return { query = "kept" } end,
  render = function(view)
    return ui.vstack {
      ui.upload {
        bind = "model_file",
        max_size = "8",
        accept = ".gguf",
        target = {
          container = "manager",
          port = 8090,
          path = "/uploads",
          authorization = { env = "UPLOAD_TOKEN" },
        },
        on_complete = "done",
      },
      ui.table { key = "rows", rows = "rows", columns = { { key = "name", title = "Name" } } },
      ui.button { "Go id", on_click = "go_id" },
      ui.button { "Go handle", on_click = "go_handle" },
      ui.text(view.state.done or ""),
    }
  end,
  actions = {
    done = function(view, ctx, args) view.state.done = args.name end,
    go_id = function(view) view:go("other") end,
    go_handle = function(view) view:go(other) end,
  },
  data = {
    rows = function(view, ctx, query)
      local search = query.search or view.state.query or ""
      return { total = 1, rows = { { name = search } } }
    end,
  },
})

plugin.page("store", { title = "Store", view = store })
plugin.provider("upload", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

type uploadDocker struct {
	stubDocker
	client *http.Client
	base   string
	token  string
}

func (host uploadDocker) OpenHTTP(dockerhost.Policy, string, int, time.Duration) (dockerhost.ContainerHTTP, error) {
	client := host.client
	if client == nil {
		client = http.DefaultClient
	}
	return dockerhost.ContainerHTTP{Client: client, BaseURL: host.base}, nil
}

func (host uploadDocker) ContainerEnvironment(context.Context, dockerhost.Policy, string) (map[string]string, error) {
	return map[string]string{"UPLOAD_TOKEN": host.token}, nil
}

type uploadCapture struct {
	authorization string
	filename      string
	body          []byte
}

func startUploadService(t *testing.T, host DockerHost) (*Service, *ViewRender) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	service.SetDocker(host)
	record, err := service.InstallSQLite(context.Background(), []byte(uploadPlugin), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil || render.Crashed {
		t.Fatalf("open: %+v %v", render, err)
	}
	t.Cleanup(func() { _ = service.CloseView(context.Background(), "login", render.Session) })
	return service, render
}

func TestViewUploadStreamsWithAuthorization(t *testing.T) {
	capture := &uploadCapture{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		capture.authorization = request.Header.Get("Authorization")
		media, params, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
		if err != nil || !strings.HasPrefix(media, "multipart/") {
			t.Errorf("content type = %s %v", request.Header.Get("Content-Type"), err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		reader := multipart.NewReader(request.Body, params["boundary"])
		part, err := reader.NextPart()
		if err != nil {
			t.Errorf("part: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		capture.filename = part.FileName()
		capture.body, _ = io.ReadAll(part)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"upload_id":"u1"}`))
	}))
	t.Cleanup(server.Close)

	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, client: server.Client(), base: server.URL, token: "manager-secret"})
	encoded, _ := json.Marshal(render.Tree)
	if strings.Contains(string(encoded), "manager-secret") || strings.Contains(string(encoded), "authorization") {
		t.Fatalf("render leaked upload authorization: %s", encoded)
	}

	uploaded, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision, "model_file", "tiny.gguf", "application/octet-stream", 4, strings.NewReader("GGUF"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if capture.authorization != "Bearer manager-secret" {
		t.Fatalf("authorization = %q", capture.authorization)
	}
	if capture.filename != "tiny.gguf" || string(capture.body) != "GGUF" {
		t.Fatalf("file = %q %q", capture.filename, capture.body)
	}
	if uploaded.Revision <= render.Revision {
		t.Fatalf("revision = %d", uploaded.Revision)
	}
	encoded, _ = json.Marshal(uploaded.Tree)
	if !strings.Contains(string(encoded), "tiny.gguf") {
		t.Fatalf("on_complete did not receive the upload: %s", encoded)
	}
}

func TestViewUploadRejectsStaleRevisionAndBadName(t *testing.T) {
	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, base: "http://127.0.0.1:1", token: "manager-secret"})
	if _, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision-1, "model_file", "tiny.gguf", "", 4, strings.NewReader("GGUF")); !errors.Is(err, ErrViewStale) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision, "model_file", "../tiny.gguf", "", 4, strings.NewReader("GGUF")); !errors.Is(err, ErrViewRejected) {
		t.Fatalf("path name: %v", err)
	}
}

func TestViewUploadEnforcesMaxSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"upload_id":"u1"}`))
	}))
	t.Cleanup(server.Close)
	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, client: server.Client(), base: server.URL, token: "manager-secret"})
	if _, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision, "model_file", "tiny.gguf", "", 9+uploadFramingBytes+1, strings.NewReader("123456789")); !errors.Is(err, ErrViewRejected) {
		t.Fatalf("declared size: %v", err)
	}
	if _, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision, "model_file", "tiny.gguf", "", -1, strings.NewReader("123456789")); !errors.Is(err, ErrViewRejected) {
		t.Fatalf("stream size: %v", err)
	}
}

func TestViewUploadCleansPipeOnClientFailure(t *testing.T) {
	failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})}
	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, client: failing, base: "http://manager:8090", token: "manager-secret"})
	before := runtime.NumGoroutine()
	for i := 0; i < 8; i++ {
		if _, err := service.ViewUpload(context.Background(), "login", render.Session, render.Revision, "model_file", "tiny.gguf", "", 4, bytes.NewReader([]byte("GGUF"))); err == nil {
			t.Fatal("expected client failure")
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+4 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("goroutines grew from %d to %d", before, runtime.NumGoroutine())
}

func TestLoadRowsOmitsEmptySearch(t *testing.T) {
	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, base: "http://127.0.0.1:1", token: "x"})
	rows, err := service.ViewData(context.Background(), "login", render.Session, ViewQuery{Key: "rows", Limit: 10})
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(rows.Rows) != 1 {
		t.Fatalf("rows = %+v", rows.Rows)
	}
	row, _ := rows.Rows[0].(map[string]any)
	if row["name"] != "kept" {
		t.Fatalf("empty search did not fall back to view state: %+v", row)
	}
}

func TestViewGoAcceptsIDAndHandle(t *testing.T) {
	service, render := startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, base: "http://127.0.0.1:1", token: "x"})
	idHandle := findClick(render.Tree, "Go id")
	next, err := service.ViewEvent(context.Background(), "login", render.Session, render.Revision, idHandle, nil, nil, "")
	if err != nil {
		t.Fatalf("go id: %v", err)
	}
	encoded, _ := json.Marshal(next.Tree)
	if !strings.Contains(string(encoded), "other") {
		t.Fatalf("view:go id did not switch: %s", encoded)
	}

	service, render = startUploadService(t, uploadDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, base: "http://127.0.0.1:1", token: "x"})
	handle := findClick(render.Tree, "Go handle")
	next, err = service.ViewEvent(context.Background(), "login", render.Session, render.Revision, handle, nil, nil, "")
	if err != nil {
		t.Fatalf("go handle: %v", err)
	}
	encoded, _ = json.Marshal(next.Tree)
	if !strings.Contains(string(encoded), "other") {
		t.Fatalf("view:go handle did not switch: %s", encoded)
	}
}

func findClick(nodes []any, text string) string {
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if node["text"] == text {
			handle, _ := node["on_click"].(string)
			return handle
		}
		if children, ok := node["children"].([]any); ok {
			if handle := findClick(children, text); handle != "" {
				return handle
			}
		}
	}
	return ""
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}
