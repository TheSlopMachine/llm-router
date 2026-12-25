package provider

import (
	"context"
	"testing"

	stdErrors "errors"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"gorm.io/gorm/clause"
)

const removalPluginSource = `local plugin = require("plugin")
local errors = require("errors")

plugin.manifest { id = "tester/removal", name = "Removal Plugin", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("removal-type", {
  chat = function(ctx, request, reply)
    error(errors.unavailable("unreachable"))
  end,
})
`

const removalPluginUpdateSource = `local plugin = require("plugin")
local errors = require("errors")

plugin.manifest { id = "tester/removal", name = "Removal Plugin", version = "1.1.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("removal-kept-type", {
  chat = function(ctx, request, reply)
    error(errors.unavailable("unreachable"))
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
	if err := query.Create(ctx, database.Handle, &token); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	allowed := []record.TokenAllowedModel{
		{TokenID: "token", ModelID: owned.ID + "/model", ProviderID: owned.ID},
		{TokenID: "token", ModelID: other.ID + "/model", ProviderID: other.ID},
	}
	if err := query.CreateInBatches(ctx, database.Handle, &allowed, len(allowed)); err != nil {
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
	remaining, err := query.Find[record.TokenAllowedModel](ctx, database.Handle)
	if err != nil {
		t.Fatalf("read allowed models: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ProviderID != other.ID {
		t.Fatalf("allowed models: got %+v, want only %s", remaining, other.ID)
	}
}

func TestPluginDeleteKeepsCredentialsAsOrphansUntilReinstalled(t *testing.T) {
	service, luaService, database, pluginID, ctx := setupRemoval(t)
	now := util.Now()
	if err := service.SyncDefaultProviders(ctx); err != nil {
		t.Fatalf("sync default providers: %v", err)
	}
	cred := record.Credential{ID: "cred-keep", ProviderID: "removal-type", Label: "Kept", Data: map[string]any{"api_key": "k"}, CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, database.Handle, &cred); err != nil {
		t.Fatalf("seed credential: %v", err)
	}

	if err := luaService.DeleteSQLite(ctx, pluginID); err != nil {
		t.Fatalf("delete plugin: %v", err)
	}
	requireProviderGone(t, ctx, service, "removal-type")
	if _, err := query.First[record.Credential](ctx, database.Handle, clause.Eq{Column: "id", Value: "cred-keep"}); err != nil {
		t.Fatalf("credential must survive plugin removal as an orphan: %v", err)
	}

	if _, err := luaService.InstallSQLite(ctx, []byte(removalPluginSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("reinstall plugin: %v", err)
	}
	if err := service.SyncDefaultProviders(ctx); err != nil {
		t.Fatalf("resync default providers: %v", err)
	}
	if _, err := service.Get(ctx, "removal-type"); err != nil {
		t.Fatalf("default provider must return after reinstall: %v", err)
	}
	if _, err := query.First[record.Credential](ctx, database.Handle, clause.Eq{Column: "id", Value: "cred-keep"}); err != nil {
		t.Fatalf("credential must remain attached after reinstall: %v", err)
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

// An installed 2.x plugin serves nothing on a 3.0 router, but it still owns
// its providers and their credentials until a 3.0 version replaces it.
func TestDeleteWithoutBackendKeepsTypesOfOldPlugins(t *testing.T) {
	service, _, database, _, ctx := setupRemoval(t)
	now := util.Now()
	legacy := record.Plugin{
		ID: "tester/legacy", DisplayName: "Legacy", Author: "tester", Version: "6.2.0", PluginAPIVersion: "2.4.0",
		Declarations: map[string]any{"handlers": map[string]any{"legacy-type": []any{"complete"}}},
		Source:       []byte("--- @plugin Legacy"), InstalledAt: now, UpdatedAt: now,
	}
	if err := query.Create(ctx, database.Handle, &legacy); err != nil {
		t.Fatalf("insert 2.x plugin row: %v", err)
	}
	owned, err := service.Create(ctx, CreateOptions{Name: "Legacy", TypeKey: "legacy-type"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	deleted, err := service.DeleteWithoutBackend(ctx)
	if err != nil {
		t.Fatalf("delete without backend: %v", err)
	}
	if len(deleted) != 0 {
		t.Fatalf("deleted %v, want nothing", deleted)
	}
	if _, err := service.Get(ctx, owned.ID); err != nil {
		t.Fatalf("the provider of a 2.x plugin must stay: %v", err)
	}
}

// A 3.0 version installed over a 2.x row of the same id updates it in
// place: the providers and credentials of the types it still serves stay.
func TestUpdateFromOldPluginKeepsCredentials(t *testing.T) {
	service, luaService, database, _, ctx := setupRemoval(t)
	now := util.Now()
	legacy := record.Plugin{
		ID: "tester/legacy", DisplayName: "Legacy", Author: "tester", Version: "6.2.0", PluginAPIVersion: "2.4.0",
		Declarations: map[string]any{"handlers": map[string]any{"legacy-type": []any{"complete"}, "dropped-type": []any{"complete"}}},
		Source:       []byte("--- @plugin Legacy"), InstalledAt: now, UpdatedAt: now,
	}
	if err := query.Create(ctx, database.Handle, &legacy); err != nil {
		t.Fatalf("insert 2.x plugin row: %v", err)
	}
	kept, err := service.Create(ctx, CreateOptions{Name: "Legacy", TypeKey: "legacy-type"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	dropped, err := service.Create(ctx, CreateOptions{Name: "Dropped", TypeKey: "dropped-type"})
	if err != nil {
		t.Fatalf("create dropped provider: %v", err)
	}
	stored := record.Credential{ID: "legacy-key", ProviderID: kept.ID, Label: "key", Data: map[string]any{"api_key": "sk-legacy"}, CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, database.Handle, &stored); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	const source = `local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "tester/legacy", name = "Legacy", version = "7.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("legacy-type", {
  credentials = { ui.raw_json_form },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	if _, err := luaService.InstallSQLite(ctx, []byte(source), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install 3.0 version: %v", err)
	}
	if _, err := query.First[record.Credential](ctx, database.Handle, clause.Eq{Column: "id", Value: "legacy-key"}); err != nil {
		t.Fatalf("the credential must survive the update: %v", err)
	}
	if _, err := service.Get(ctx, kept.ID); err != nil {
		t.Fatalf("the provider must survive the update: %v", err)
	}
	requireProviderGone(t, ctx, service, dropped.ID)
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
