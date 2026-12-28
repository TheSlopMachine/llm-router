package luaplugin

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const echoPlugin = `
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
local t = ui.t

plugin.manifest {
  id = "test/echo",
  name = "Echo",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.echo.example" },
}

plugin.locales { en = { ["echo.title"] = "Echo" } }

local calls = 0

plugin.provider("echo", {
  models = { { name = "echo-1", display_name = "Echo 1" } },
  model_overrides = { ["echo-1"] = { context_window = 4096 } },
  chat = function(ctx, request, reply)
    calls = calls + 1
    if request.messages[1].content == "fail" then
      error(errors.rate_limit("slow down", { retry_after = "30s" }))
    end
    reply:reasoning("thinking")
    reply:text("echo: ")
    reply:text(request.messages[1].content)
    local index = reply:tool_call { name = "lookup", arguments = { q = "x" } }
    reply:tool_arguments(index, "")
    reply:usage { input_tokens = 3, output_tokens = 2, cost = 0.5 }
    reply:finish("tool_calls")
  end,
})
`

func installTestRecord(t *testing.T, service *Service, source string) *PluginRecord {
	t.Helper()
	prepared, err := service.prepare(context.Background(), InstallRequest{Source: []byte(source)})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	record := &PluginRecord{
		ID: prepared.manifest.ID, Version: prepared.manifest.Version, PluginAPI: prepared.manifest.API,
		AllowHosts: prepared.manifest.Hosts, Descriptor: prepared.descriptor, Source: []byte(source),
	}
	service.mu.Lock()
	for _, key := range record.TypeKeys() {
		service.registry[key] = record
	}
	service.mu.Unlock()
	return record
}

func chatRequest(text string) *models.ChatCompletionRequest {
	return &models.ChatCompletionRequest{Model: models.ModelId("echo/echo-1"), Messages: []models.ChatMessage{{Role: "user", Content: text}}}
}

func TestManifestReadsWithoutRunningTheFile(t *testing.T) {
	manifest, err := ParseManifest([]byte(echoPlugin))
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if manifest.ID != "test/echo" || manifest.Version != "1.0.0" || len(manifest.Hosts) != 1 {
		t.Fatalf("unexpected manifest %+v", manifest)
	}
}

func TestInstallRefusesReservedProviderKeys(t *testing.T) {
	service := newService(nil)
	for _, key := range []string{"custom", "virtual", "network"} {
		source := strings.Replace(echoPlugin, `plugin.provider("echo"`, `plugin.provider("`+key+`"`, 1)
		_, err := service.prepare(context.Background(), InstallRequest{Source: []byte(source)})
		if err == nil || !strings.Contains(err.Error(), "is reserved by the router") {
			t.Errorf("key %q: %v", key, err)
		}
	}
}

func TestChatWritesUnaryAndStreamAnswers(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, echoPlugin)
	meta := HandlerMeta{TypeKey: "echo", Model: models.ModelId("echo/echo-1")}
	var record RequestRecord
	meta.Record = func(served RequestRecord) { record = served }
	response, err := service.Complete(context.Background(), meta, chatRequest("hi"))
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	message := response.Choices[0].Message
	if message.Content != "echo: hi" || message.ReasoningContent != "thinking" {
		t.Fatalf("unexpected message %+v", message)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].Function.Arguments != `{"q":"x"}` {
		t.Fatalf("unexpected tool calls %+v", message.ToolCalls)
	}
	if response.Choices[0].FinishReason != "tool_calls" || response.Usage.TotalTokens != 5 {
		t.Fatalf("unexpected finish or usage %+v", response)
	}
	if record.Cost == nil || record.Cost.Amount != 0.5 {
		t.Fatalf("cost not recorded: %+v", record)
	}
	var stream bytes.Buffer
	if err := service.CompleteStream(context.Background(), meta, chatRequest("again"), &stream); err != nil {
		t.Fatalf("stream: %v", err)
	}
	text := stream.String()
	if !strings.Contains(text, `"content":"again"`) || !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatalf("unexpected stream %q", text)
	}
}

func TestTypedPluginErrorsKeepTheirCode(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, echoPlugin)
	_, err := service.Complete(context.Background(), HandlerMeta{TypeKey: "echo", Model: models.ModelId("echo/echo-1")}, chatRequest("fail"))
	var pluginError *PluginError
	if !errors.As(err, &pluginError) {
		t.Fatalf("expected a plugin error, got %v", err)
	}
	if pluginError.Err.Code != "rate_limit" || pluginError.ProviderError().Headers["Retry-After"] != "30" {
		t.Fatalf("unexpected error %+v", pluginError.ProviderError())
	}
}

func TestStaticCatalogAppliesOverrides(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, echoPlugin)
	infos, err := service.GetModelInfos(context.Background(), "", "echo", nil)
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if len(infos) != 1 || infos[0].Name != "echo-1" || infos[0].ContextWindow != 4096 {
		t.Fatalf("unexpected catalog %+v", infos)
	}
}

const filterPlugin = `
local plugin = require("plugin")
plugin.manifest { id = "test/filter", name = "Filter", version = "1.0.0", api = "3.0", hosts = { "filter.example" } }
plugin.provider("filter", {
  models = { { name = "filter-1" }, { name = "length-1" } },
  chat = function(ctx, request, reply)
    reply:finish(request.model == "length-1" and "length" or "content_filter")
  end,
})
`

func TestContentFilterStopIsAnAnswer(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, filterPlugin)
	meta := HandlerMeta{TypeKey: "filter", Model: models.ModelId("filter/filter-1")}
	response, err := service.Complete(context.Background(), meta, chatRequest("hi"))
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if response.Choices[0].FinishReason != "content_filter" || response.Choices[0].Message.Content != "" {
		t.Fatalf("unexpected answer %+v", response.Choices[0])
	}
	lengthMeta := HandlerMeta{TypeKey: "filter", Model: models.ModelId("filter/length-1")}
	lengthRequest := chatRequest("hi")
	lengthRequest.Model = lengthMeta.Model
	response, err = service.Complete(context.Background(), lengthMeta, lengthRequest)
	if err != nil {
		t.Fatalf("complete length: %v", err)
	}
	if response.Choices[0].FinishReason != "length" {
		t.Fatalf("unexpected length answer %+v", response.Choices[0])
	}
	var stream bytes.Buffer
	if err := service.CompleteStream(context.Background(), meta, chatRequest("hi"), &stream); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if !strings.Contains(stream.String(), `"finish_reason":"content_filter"`) {
		t.Fatalf("unexpected stream %q", stream.String())
	}
}

func TestStatesAreReused(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, echoPlugin)
	meta := HandlerMeta{TypeKey: "echo", Model: models.ModelId("echo/echo-1")}
	for i := 0; i < 3; i++ {
		if _, err := service.Complete(context.Background(), meta, chatRequest("hi")); err != nil {
			t.Fatalf("complete %d: %v", i, err)
		}
	}
	bucket := bucketKey(service.registry["echo"], "echo")
	sb, ok := service.pool.Acquire(bucket)
	if !ok {
		t.Fatal("no idle state kept")
	}
	defer sb.Close()
	if extra, again := service.pool.Acquire(bucket); again {
		extra.Close()
		t.Fatal("sequential calls built more than one state")
	}
}

func TestDropProgramsEvictsOnlyTargetPlugin(t *testing.T) {
	service := newService(nil)
	service.programs = map[string]*program{
		"test/alpha@1.0.0": {},
		"test/alpha@1.1.0": {},
		"test/beta@1.0.0":  {},
	}
	service.dropPrograms("test/alpha")
	if len(service.programs) != 1 {
		t.Fatalf("expected 1 remaining program, got %d", len(service.programs))
	}
	if _, ok := service.programs["test/beta@1.0.0"]; !ok {
		t.Fatal("dropPrograms evicted another plugin's program")
	}
}

func pluginSource(id, version, provider string) string {
	return `
local plugin = require("plugin")
plugin.manifest {
  id = "` + id + `",
  name = "` + provider + `",
  version = "` + version + `",
  api = "3.0",
  hosts = { "` + provider + `.example" },
}
plugin.provider("` + provider + `", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
}

func TestRebuildDropsStaleProgramsKeepsOthers(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	ctx := context.Background()
	if _, err := service.Install(ctx, InstallRequest{Source: []byte(pluginSource("test/alpha", "1.0.0", "alpha"))}); err != nil {
		t.Fatalf("install alpha: %v", err)
	}
	if _, err := service.Install(ctx, InstallRequest{Source: []byte(pluginSource("test/beta", "1.0.0", "beta"))}); err != nil {
		t.Fatalf("install beta: %v", err)
	}
	updated, err := service.GetSQLite(ctx, "test/alpha")
	if err != nil {
		t.Fatalf("get alpha: %v", err)
	}
	updated.Version = "1.1.0"
	if err := service.writeRecord(ctx, updated); err != nil {
		t.Fatalf("write alpha 1.1.0: %v", err)
	}
	service.mu.Lock()
	service.programs["test/alpha@1.0.0"] = &program{}
	service.programs["test/beta@1.0.0"] = &program{}
	service.mu.Unlock()
	if err := service.rebuild(ctx); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	service.mu.Lock()
	_, oldAlpha := service.programs["test/alpha@1.0.0"]
	_, betaKept := service.programs["test/beta@1.0.0"]
	service.mu.Unlock()
	if oldAlpha {
		t.Fatal("rebuild kept the old alpha program")
	}
	if !betaKept {
		t.Fatal("rebuild dropped another plugin's program")
	}
}

func TestProgramForDoesNotRecacheStaleVersion(t *testing.T) {
	service := newService(nil)
	stale := installTestRecord(t, service, echoPlugin)
	current := *stale
	current.Version = "1.1.0"
	service.mu.Lock()
	service.registry["echo"] = &current
	service.mu.Unlock()
	compiled, err := service.programFor(stale)
	if err != nil {
		t.Fatalf("programFor: %v", err)
	}
	if compiled == nil {
		t.Fatal("in-flight call needs the compiled program")
	}
	service.mu.Lock()
	_, recached := service.programs["test/echo@1.0.0"]
	service.mu.Unlock()
	if recached {
		t.Fatal("programFor re-cached a stale version")
	}
}
