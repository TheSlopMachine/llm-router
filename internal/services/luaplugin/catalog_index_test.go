package luaplugin_test

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const catalogPlugin = `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/catalog", name = "Catalog", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("catalog", {
  credentials = { ui.raw_json_form },
  models_per_credential = true,
  models = function(ctx, credential)
    if credential.data.broken then error("the upstream is down") end
    return { { name = credential.data.model, meter_group = "large" } }
  end,
  test_credential = function(ctx, credential) return "healthy" end,
  chat = function(ctx, request, reply)
    local keys = {}
    for _, credential in ipairs(ctx.credentials:usable { model = request.model }) do keys[#keys + 1] = credential.data.model end
    reply:text(table.concat(keys, ","))
    reply:finish("stop")
  end,
})
`

func TestCatalogSurvivesARestartAndAFailedFetch(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	start := func() (*luaplugin.Service, *provider.GormService, *credential.GormService) {
		service, err := luaplugin.New(database, nil)
		if err != nil {
			t.Fatalf("start plugins: %v", err)
		}
		providers := provider.NewGorm(database)
		providers.SetLuaService(service)
		return service, providers, credential.NewGorm(database, providers)
	}
	service, providers, credentials := start()
	if _, err := service.InstallSQLite(ctx, []byte(catalogPlugin), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	instance, err := providers.Create(ctx, provider.CreateOptions{Name: "Catalog", TypeKey: "catalog"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	for _, model := range []string{"a", "b"} {
		if _, err := credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: model, Data: map[string]any{"model": model}}); err != nil {
			t.Fatalf("add credential: %v", err)
		}
	}
	usable := func(service *luaplugin.Service) string {
		response, err := service.Complete(ctx, luaplugin.HandlerMeta{ProviderID: instance.ID, TypeKey: "catalog", Model: "catalog/a"}, &models.ChatCompletionRequest{
			Model: "catalog/a", Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("complete: %v", err)
		}
		return response.Choices[0].Message.Content
	}
	if _, err := service.GetModelInfos(ctx, instance.ID, "catalog", nil); err != nil {
		t.Fatalf("fetch catalog: %v", err)
	}

	restarted, _, credentials := start()
	if group := restarted.ModelGroup(instance.ID, "a"); group != "large" {
		t.Fatalf("meter group after a restart: %q", group)
	}
	if keys := usable(restarted); keys != "a" {
		t.Fatalf("credentials after a restart: %q, want only the one that lists the model", keys)
	}

	stored, err := credentials.ListByProvider(ctx, instance.ID)
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	for _, candidate := range stored {
		if candidate.Label == "a" {
			if err := credentials.Update(ctx, candidate.ID, map[string]any{"model": "a", "broken": true}, nil); err != nil {
				t.Fatalf("break credential: %v", err)
			}
		}
	}
	if _, err := restarted.GetModelInfos(ctx, instance.ID, "catalog", nil); err != nil {
		t.Fatalf("fetch catalog again: %v", err)
	}
	if keys := usable(restarted); keys != "a" {
		t.Fatalf("credentials after a failed fetch: %q", keys)
	}
	if !restarted.ModelsPerCredential("catalog") {
		t.Fatal("expected ModelsPerCredential to return true")
	}
	index := restarted.ModelCredentials(instance.ID)
	if len(index["a"]) != 1 || len(index["b"]) != 1 {
		t.Fatalf("ModelCredentials = %+v, want one credential per model", index)
	}
	if err := restarted.ForgetCredentials(ctx, index["a"]); err != nil {
		t.Fatalf("forget credential: %v", err)
	}
	if after := restarted.ModelCredentials(instance.ID); len(after["a"]) != 0 || len(after["b"]) != 1 {
		t.Fatalf("ModelCredentials after forget = %+v", after)
	}

	if err := restarted.ForgetProvider(ctx, instance.ID); err != nil {
		t.Fatalf("forget provider: %v", err)
	}
	again, _, _ := start()
	if group := again.ModelGroup(instance.ID, "a"); group != "" {
		t.Fatalf("meter group of a forgotten provider: %q", group)
	}
}
