package provider

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const iconTypePluginSource = `local plugin = require("plugin")
local errors = require("errors")

plugin.manifest { id = "tester/icon-type", name = "Icon Type Plugin", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("icon-type", {
  icon = "https://example.com/plugin.svg",
  chat = function(ctx, request, reply)
    error(errors.unavailable("unreachable"))
  end,
})
`

func TestIconPrefersOwnThenPluginType(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	if _, err := luaService.InstallSQLite(ctx, []byte(iconTypePluginSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	service := NewGorm(database)
	service.SetLuaService(luaService)
	cases := map[string]struct {
		instance models.ProviderInstance
		want     string
	}{
		"own icon wins":     {models.ProviderInstance{TypeKey: "icon-type", IconURL: "https://example.com/own.svg"}, "https://example.com/own.svg"},
		"plugin type icon":  {models.ProviderInstance{TypeKey: "icon-type"}, "https://example.com/plugin.svg"},
		"unknown type none": {models.ProviderInstance{TypeKey: "missing-type"}, ""},
	}
	for name, testCase := range cases {
		if got := service.Icon(&testCase.instance); got != testCase.want {
			t.Errorf("%s: got %q, want %q", name, got, testCase.want)
		}
	}
}

func TestIconWithoutPluginService(t *testing.T) {
	service := NewGorm(nil)
	if got := service.Icon(&models.ProviderInstance{TypeKey: "custom", IconURL: "https://example.com/own.svg"}); got != "https://example.com/own.svg" {
		t.Fatalf("got %q", got)
	}
	if got := service.Icon(&models.ProviderInstance{TypeKey: "custom"}); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}
