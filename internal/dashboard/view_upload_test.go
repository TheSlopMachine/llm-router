package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

const dashboardUploadPlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest {
  id = "tester/view-upload",
  name = "View Upload",
  version = "1.0.0",
  api = "3.0",
  hosts = { "example.com" },
  docker = {
    images = { box = "ghcr.io/example/box@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "64MiB", cpu = 1 },
  },
}

local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.upload {
      bind = "model_file",
      max_size = "1MiB",
      target = { container = "manager", port = 8090, path = "/uploads" },
    }
  end,
})

plugin.page("store", { title = "Store", view = store })
plugin.provider("viewupload", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

type dashboardUploadDocker struct {
	server *httptest.Server
}

func (dashboardUploadDocker) Ensure(context.Context, dockerhost.Policy, string, dockerhost.ContainerSpec) (dockerhost.Status, error) {
	return dockerhost.Status{}, nil
}
func (dashboardUploadDocker) Compose(context.Context, dockerhost.Policy, string, dockerhost.ProjectSpec) (dockerhost.ProjectStatus, error) {
	return dockerhost.ProjectStatus{}, nil
}
func (dashboardUploadDocker) Status(context.Context, dockerhost.Policy, string) (any, error) {
	return nil, nil
}
func (dashboardUploadDocker) List(context.Context, dockerhost.Policy) ([]dockerhost.Status, error) {
	return nil, nil
}
func (dashboardUploadDocker) Start(context.Context, dockerhost.Policy, string) (any, error) {
	return nil, nil
}
func (dashboardUploadDocker) Stop(context.Context, dockerhost.Policy, string, int) (any, error) {
	return nil, nil
}
func (dashboardUploadDocker) Remove(context.Context, dockerhost.Policy, string, bool) error {
	return nil
}
func (dashboardUploadDocker) Logs(context.Context, dockerhost.Policy, string, int) (string, error) {
	return "", nil
}
func (dashboardUploadDocker) PutBlob(context.Context, dockerhost.Policy, string, string, io.Reader, int64) error {
	return nil
}
func (dashboardUploadDocker) RunCommand(context.Context, dockerhost.Policy, string, []string, dockerhost.CommandOptions) (dockerhost.CommandResult, error) {
	return dockerhost.CommandResult{}, nil
}
func (dashboardUploadDocker) Wait(context.Context, dockerhost.Policy, string, int, time.Duration) (any, error) {
	return nil, nil
}
func (host dashboardUploadDocker) OpenHTTP(dockerhost.Policy, string, int, time.Duration) (dockerhost.ContainerHTTP, error) {
	return dockerhost.ContainerHTTP{Client: host.server.Client(), BaseURL: host.server.URL}, nil
}
func (dashboardUploadDocker) ContainerEnvironment(context.Context, dockerhost.Policy, string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (dashboardUploadDocker) Connection(context.Context) (dockerhost.ConnectionSettings, error) {
	return dockerhost.ConnectionSettings{Endpoint: "fake://docker"}, nil
}
func (dashboardUploadDocker) Refresh(dockerhost.Policy, bool)            {}
func (dashboardUploadDocker) StopPlugin(context.Context, string) error   { return nil }
func (dashboardUploadDocker) RemovePlugin(context.Context, string) error { return nil }
func (dashboardUploadDocker) HostCapacity(context.Context) (float64, int64, error) {
	return 8, 16 << 30, nil
}
func (dashboardUploadDocker) GPUCapable(context.Context) (bool, error) { return false, nil }
func (dashboardUploadDocker) ApplyResources(context.Context, dockerhost.Policy) error {
	return nil
}

func seedUploadDashboard(t *testing.T) (*Handler, *luaplugin.ViewRender) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"upload_id":"u1"}`))
	}))
	t.Cleanup(server.Close)

	h, _, database := newProvidersUIHandler(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	t.Cleanup(luaService.Close)
	luaService.SetDocker(dashboardUploadDocker{server: server})
	record, err := luaService.InstallSQLite(context.Background(), []byte(dashboardUploadPlugin), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	h.luaService = luaService
	render, err := luaService.OpenView(context.Background(), luaplugin.ViewOpen{
		Login: privateViewLogin, Slot: luaplugin.SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil || render.Crashed {
		t.Fatalf("open: %+v %v", render, err)
	}
	return h, render
}

func uploadRequest(t *testing.T, session, bind, revision, filename, body string) *http.Request {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := privateRequest(http.MethodPost, "/api/llm-router/dashboard/views/"+session+"/uploads?bind="+bind+"&revision="+revision, buffer.String())
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.SetPathValue("session", session)
	return request
}

func TestViewUploadRouteRequiresRevision(t *testing.T) {
	h, render := seedUploadDashboard(t)
	request := uploadRequest(t, render.Session, "model_file", "", "tiny.gguf", "GGUF")
	recorder := httptest.NewRecorder()
	h.apiViewUpload(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing revision: got %d, body %s", recorder.Code, recorder.Body.String())
	}

	stale := uploadRequest(t, render.Session, "model_file", "1", "tiny.gguf", "GGUF")
	if render.Revision == 1 {
		stale = uploadRequest(t, render.Session, "model_file", "99", "tiny.gguf", "GGUF")
	}
	recorder = httptest.NewRecorder()
	h.apiViewUpload(recorder, stale)
	if recorder.Code != http.StatusConflict || responseErrorCode(t, recorder) != errorCodeViewStale {
		t.Fatalf("stale revision: got %d, body %s", recorder.Code, recorder.Body.String())
	}

	ok := uploadRequest(t, render.Session, "model_file", jsonNumber(render.Revision), "tiny.gguf", "GGUF")
	recorder = httptest.NewRecorder()
	h.apiViewUpload(recorder, ok)
	if recorder.Code != http.StatusOK {
		t.Fatalf("upload: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	var next luaplugin.ViewRender
	if err := json.Unmarshal(recorder.Body.Bytes(), &next); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func TestViewUploadRouteRejectsSeparatorName(t *testing.T) {
	h, render := seedUploadDashboard(t)
	request := uploadRequest(t, render.Session, "model_file", jsonNumber(render.Revision), "../tiny.gguf", "GGUF")
	recorder := httptest.NewRecorder()
	h.apiViewUpload(recorder, request)
	if recorder.Code != http.StatusBadRequest || responseErrorCode(t, recorder) != errorCodeViewRejected {
		t.Fatalf("separator name: got %d, body %s", recorder.Code, recorder.Body.String())
	}

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.WriteField("extra", "value"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	extra := privateRequest(http.MethodPost, "/api/llm-router/dashboard/views/"+render.Session+"/uploads?bind=model_file&revision="+jsonNumber(render.Revision), buffer.String())
	extra.Header.Set("Content-Type", writer.FormDataContentType())
	extra.SetPathValue("session", render.Session)
	recorder = httptest.NewRecorder()
	h.apiViewUpload(recorder, extra)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unexpected field: got %d, body %s", recorder.Code, recorder.Body.String())
	}
}

func TestUploadPartNameRejectsEncodedTraversal(t *testing.T) {
	if got := uploadPartName(`form-data; name="file"; filename*=UTF-8''..%2Ftiny.gguf`); got != "../tiny.gguf" {
		t.Fatalf("filename* = %q, want ../tiny.gguf", got)
	}
	if got := uploadPartName(`form-data; name="file"; filename="safe.gguf"; filename*=UTF-8''..%2Ftiny.gguf`); got != "../tiny.gguf" {
		t.Fatalf("mixed filename* = %q, want ../tiny.gguf", got)
	}
}
