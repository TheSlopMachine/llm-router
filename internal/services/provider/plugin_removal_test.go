package provider

import (
	"context"
	"testing"

	stdErrors "errors"

	"gorm.io/gorm"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

const removalPluginSource = `--- @plugin Removal Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 1.2
--- @allow_host example.com

llm_router.register("removal-type", {
  complete = function(ctx, request)
    return nil, { message = "unreachable" }
  end,
})
`

const removalPluginUpdateSource = `--- @plugin Removal Plugin
--- @author tester
--- @version 1.1.0
--- @plugin_api 1.2
--- @allow_host example.com

llm_router.register("removal-kept-type", {
  complete = function(ctx, request)
    return nil, { message = "unreachable" }
  end,
})
`

// setupRemoval wires the provider and plugin services the way the server
// does and installs the removal plugin.
func setupRemoval(t *testing.T) (*GormService, *luaplugin.Service, *db.Database, string, context.Context) {
	t.Helper()
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	service := NewGorm(database)
	service.SetLuaService(luaService)
	luaService.SetOnTypesRemoved(service.DeleteByTypes)
	installed, err := luaService.InstallSQLite(ctx, []byte(removalPluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return service, luaService, database, installed.ID, ctx
}

func requireProviderGone(t *testing.T, ctx context.Context, service *GormService, identifier string) {
	t.Helper()
	if _, err := service.Get(ctx, identifier); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("provider %s: got %v, want not found", identifier, err)
	}
}

func TestPluginDeleteRemovesItsProviders(t *testing.T) {
	service, luaService, database, pluginID, ctx := setupRemoval(t)
	owned, err := service.Create(ctx, CreateOptions{Name: "Owned", TypeKey: "removal-type", Qualifier: "owned"})
	if err != nil {
		t.Fatalf("create owned: %v", err)
	}
	other, err := service.Create(ctx, CreateOptions{Name: "Other", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	token := record.RouterToken{ID: "token", Name: "token", TokenHash: "hash", CreatedAt: util.Now()}
	if err := gorm.G[record.RouterToken](database.Handle).Create(ctx, &token); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	allowed := []record.TokenAllowedModel{
		{TokenID: "token", ModelID: owned.ID + "/model", ProviderID: owned.ID},
		{TokenID: "token", ModelID: other.ID + "/model", ProviderID: other.ID},
	}
	if err := gorm.G[record.TokenAllowedModel](database.Handle).CreateInBatches(ctx, &allowed, len(allowed)); err != nil {
		t.Fatalf("seed allowed models: %v", err)
	}

	if err := luaService.DeleteSQLite(ctx, pluginID); err != nil {
		t.Fatalf("delete plugin: %v", err)
	}

	requireProviderGone(t, ctx, service, owned.ID)
	// The seeded default provider of the type goes too.
	requireProviderGone(t, ctx, service, "removal-type")
	if _, err := service.Get(ctx, other.ID); err != nil {
		t.Fatalf("provider of another type must stay: %v", err)
	}
	remaining, err := gorm.G[record.TokenAllowedModel](database.Handle).Find(ctx)
	if err != nil {
		t.Fatalf("read allowed models: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ProviderID != other.ID {
		t.Fatalf("allowed models: got %+v, want only %s", remaining, other.ID)
	}
}

func TestPluginUpdateDroppingTypeRemovesItsProviders(t *testing.T) {
	service, luaService, _, _, ctx := setupRemoval(t)
	owned, err := service.Create(ctx, CreateOptions{Name: "Owned", TypeKey: "removal-type", Qualifier: "owned"})
	if err != nil {
		t.Fatalf("create owned: %v", err)
	}
	if _, err := luaService.InstallSQLite(ctx, []byte(removalPluginUpdateSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("update: %v", err)
	}
	requireProviderGone(t, ctx, service, owned.ID)
}

func TestDeleteWithoutBackendKeepsServedTypes(t *testing.T) {
	service, luaService, _, pluginID, ctx := setupRemoval(t)
	service.RegisterGoAdapter(testutil.NewMockAdapter(TypeCustom))
	owned, err := service.Create(ctx, CreateOptions{Name: "Owned", TypeKey: "removal-type", Qualifier: "owned"})
	if err != nil {
		t.Fatalf("create owned: %v", err)
	}
	orphan, err := service.Create(ctx, CreateOptions{Name: "Orphan", TypeKey: "removed-type"})
	if err != nil {
		t.Fatalf("create orphan: %v", err)
	}
	custom, err := service.Create(ctx, CreateOptions{Name: "Custom", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("create custom: %v", err)
	}
	// A disabled plugin still owns its types.
	if _, err := luaService.SetDisabled(ctx, pluginID, true); err != nil {
		t.Fatalf("disable plugin: %v", err)
	}

	deleted, err := service.DeleteWithoutBackend(ctx)
	if err != nil {
		t.Fatalf("delete without backend: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != orphan.ID {
		t.Fatalf("deleted %v, want only %s", deleted, orphan.ID)
	}
	requireProviderGone(t, ctx, service, orphan.ID)
	for _, identifier := range []string{owned.ID, custom.ID} {
		if _, err := service.Get(ctx, identifier); err != nil {
			t.Fatalf("provider %s must stay: %v", identifier, err)
		}
	}
}
