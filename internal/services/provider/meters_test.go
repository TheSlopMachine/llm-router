package provider

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const meteredPluginSource = `local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "tester/metered", name = "Metered", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("metered", {
  credentials = { ui.raw_json_form },
  test_credential = function(ctx, credential) return "healthy" end,
  meters = {
    credits = { title = "Credits", unit = "credits", scope = "credential", window = "month", overage = { amount = 0.04, currency = "USD" } },
  },
  chat = function(ctx, request, reply) reply:text("ok") reply:finish("stop") end,
})
`

func TestOverageNeedsTheProviderSwitch(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	plugins, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("plugins: %v", err)
	}
	service := NewGorm(database)
	service.SetLuaService(plugins)
	service.RegisterGoAdapter(testutil.NewMockAdapter("built-in"))
	if _, err := plugins.InstallSQLite(ctx, []byte(meteredPluginSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	overage := func(qualifier string, config map[string]any) *luaplugin.Overage {
		instance, err := service.Create(ctx, CreateOptions{Name: "Metered", TypeKey: "metered", Qualifier: qualifier, Config: config})
		if err != nil {
			t.Fatalf("create provider: %v", err)
		}
		declared, err := service.Meters(ctx, instance.ID)
		if err != nil || len(declared) != 1 {
			t.Fatalf("meters = %+v, %v", declared, err)
		}
		return declared[0].Overage
	}
	if got := overage("off", nil); got != nil {
		t.Fatalf("overage without the switch = %+v", got)
	}
	if got := overage("on", map[string]any{AllowOverageKey: true}); got == nil || got.Amount != 0.04 {
		t.Fatalf("overage with the switch = %+v", got)
	}
	if got := overage("other", nil); got != nil {
		t.Fatalf("one provider changed the meters of another: %+v", got)
	}

	builtIn, err := service.Create(ctx, CreateOptions{Name: "Built-in", TypeKey: "built-in"})
	if err != nil {
		t.Fatalf("create built-in provider: %v", err)
	}
	if declared, err := service.Meters(ctx, builtIn.ID); err != nil || len(declared) != 0 {
		t.Fatalf("built-in meters = %+v, %v", declared, err)
	}
}
