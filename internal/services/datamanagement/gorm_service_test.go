package datamanagement

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	configsvc "github.com/TheSlopMachine/llm-router/internal/services/config"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

type dataStack struct {
	database     *db.Database
	service      *GormService
	providers    *provider.GormService
	credentials  *credential.GormService
	virtuals     *virtual.GormService
	tokens       *token.GormService
	modelInfo    *modelinfo.GormService
	plugins      *luaplugin.Service
	repositories *pluginrepo.Service
	proxies      *proxypool.Service
	settings     *configsvc.Service
}

func newDataStack(t *testing.T) *dataStack {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	plugins, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new lua plugin service: %v", err)
	}
	providers := provider.NewGorm(database)
	providers.SetLuaService(plugins)
	providers.RegisterGoAdapter(&generic.Adapter{})
	if err := providers.EnsureSeeded(context.Background()); err != nil {
		t.Fatalf("seed providers: %v", err)
	}
	credentials := credential.NewGorm(database, providers)
	modelInfo := modelinfo.NewGorm(database, providers, credentials, 0)
	virtuals := virtual.NewGorm(database, providers, modelInfo)
	tokens := token.NewGorm(database)
	repositories := pluginrepo.New(database)
	proxies, err := proxypool.New(database)
	if err != nil {
		t.Fatalf("new proxy service: %v", err)
	}
	settings := configsvc.New(database)

	service := NewGorm(Dependencies{
		Providers:     providers,
		Credentials:   credentials,
		Virtual:       virtuals,
		Tokens:        tokens,
		ModelInfo:     modelInfo,
		Plugins:       plugins,
		Repositories:  repositories,
		Proxy:         proxies,
		Settings:      settings,
		RouterVersion: "1.2.3",
	})
	return &dataStack{
		database:     database,
		service:      service,
		providers:    providers,
		credentials:  credentials,
		virtuals:     virtuals,
		tokens:       tokens,
		modelInfo:    modelInfo,
		plugins:      plugins,
		repositories: repositories,
		proxies:      proxies,
		settings:     settings,
	}
}

func installCustomProvider(t *testing.T, stack *dataStack, name string) (*models.ProviderInstance, *models.Credential) {
	t.Helper()
	ctx := context.Background()
	instance, err := stack.providers.Create(ctx, provider.CreateOptions{
		Name:    name,
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://example.test/v1"},
	})
	if err != nil {
		t.Fatalf("create custom provider %s: %v", name, err)
	}
	cred, err := stack.credentials.Add(ctx, credential.AddOptions{
		ProviderID: instance.ID,
		Label:      name + "-key",
		Data:       map[string]any{"api_key": "sk-test-" + name},
	})
	if err != nil {
		t.Fatalf("add credential for %s: %v", name, err)
	}
	return instance, cred
}

func findSectionStats(stats []SectionStats, section Section) (SectionStats, bool) {
	for _, entry := range stats {
		if entry.Section == section {
			return entry, true
		}
	}
	return SectionStats{}, false
}

func findItemCounts(sections []SectionCounts, section Section, kind ItemKind) (ItemCounts, bool) {
	for _, s := range sections {
		if s.Section != section {
			continue
		}
		for _, item := range s.Items {
			if item.Kind == kind {
				return item, true
			}
		}
	}
	return ItemCounts{}, false
}

func TestStatsReflectsCountsAndAvailability(t *testing.T) {
	t.Parallel()
	stack := newDataStack(t)
	ctx := context.Background()

	if _, err := stack.plugins.InstallSQLite(ctx, []byte(mockplugin.Chat().Source), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	customProvider, _ := installCustomProvider(t, stack, "alpha")
	if err := stack.virtuals.Create(ctx, &models.VirtualModel{
		Name:   "manual-vm",
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(customProvider.ID + "/gpt-4o")}},
	}); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	if _, err := stack.tokens.Create(ctx, token.CreateOptions{
		Name:  "ci-token",
		Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true},
	}); err != nil {
		t.Fatalf("create token: %v", err)
	}

	stats, err := stack.service.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if providersStats, ok := findSectionStats(stats, SectionProviders); !ok || providersStats.Count != 1 {
		t.Errorf("providers stats = %+v (ok=%v), want count 1 (built-in virtual excluded)", providersStats, ok)
	}
	if vmStats, ok := findSectionStats(stats, SectionVirtualModels); !ok || vmStats.Count != 1 {
		t.Errorf("virtual models stats = %+v (ok=%v), want count 1", vmStats, ok)
	}
	if tokenStats, ok := findSectionStats(stats, SectionTokens); !ok || tokenStats.Count != 1 || !tokenStats.NeedsSecrets {
		t.Errorf("tokens stats = %+v (ok=%v)", tokenStats, ok)
	}
	if pluginStats, ok := findSectionStats(stats, SectionPlugins); !ok || pluginStats.Count != 1 {
		t.Errorf("plugins stats = %+v (ok=%v)", pluginStats, ok)
	}
}

func TestExportValidationAndProviderSelection(t *testing.T) {
	t.Parallel()
	stack := newDataStack(t)
	ctx := context.Background()

	if _, _, err := stack.service.Export(ctx, ExportOptions{Secrets: SecretsMode("unknown")}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("unknown secrets mode: want ErrInvalidInput, got %v", err)
	}

	first, _ := installCustomProvider(t, stack, "first")
	_, _ = installCustomProvider(t, stack, "second")
	archive, filename, err := stack.service.Export(ctx, ExportOptions{
		ProviderIDs: []string{first.ID},
		Secrets:     SecretsPlain,
	})
	if err != nil {
		t.Fatalf("export filtered providers: %v", err)
	}
	if filename == "" {
		t.Error("expected non-empty backup filename")
	}
	content, err := readBackupArchive(archive, "")
	if err != nil {
		t.Fatalf("read exported archive: %v", err)
	}
	if len(content.providers) != 1 || content.providers[0].instance.ID != first.ID {
		t.Fatalf("filtered providers = %+v, want only %s", content.providers, first.ID)
	}
	if !content.has(SectionPlugins) || !content.has(SectionProxy) {
		t.Fatalf("provider export must carry required sections: %v", content.sections)
	}
	if _, _, err := stack.service.Export(ctx, ExportOptions{ProviderIDs: []string{"missing"}, Secrets: SecretsPlain}); !errors.Is(err, apierrors.ErrNotFound) {
		t.Errorf("unknown provider ID: want ErrNotFound, got %v", err)
	}
}

func TestFullExportPreviewAndImportMergeRestore(t *testing.T) {
	t.Parallel()
	source := newDataStack(t)
	ctx := context.Background()

	if _, err := source.plugins.InstallSQLite(ctx, []byte(mockplugin.Chat().Source), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	if err := source.settings.PutSettings(ctx, models.RouterConfiguration{ModelsFilter: "enabled"}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	customProvider, cred := installCustomProvider(t, source, "acme")
	if err := source.modelInfo.SetOverride(ctx, models.ModelOverride{ProviderID: customProvider.ID, Name: "gpt-4o", Disabled: true}); err != nil {
		t.Fatalf("set override: %v", err)
	}
	if err := source.virtuals.Create(ctx, &models.VirtualModel{
		Name:   "router-vm",
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(customProvider.ID + "/gpt-4o")}},
	}); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	createdToken, err := source.tokens.Create(ctx, token.CreateOptions{
		Name: "app-token",
		Rules: models.AccessRules{
			AllowedProviders:   []string{customProvider.ID},
			AllowedModels:      []models.ModelId{models.ModelId(customProvider.ID + "/gpt-4o")},
			AllowedCredentials: []string{cred.ID},
		},
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsPlain})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target := newDataStack(t)
	// Seed an extra token on target so restore mode removal can be verified.
	extraToken, err := target.tokens.Create(ctx, token.CreateOptions{
		Name:  "extra-token",
		Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true},
	})
	if err != nil {
		t.Fatalf("create extra token: %v", err)
	}

	preview, err := target.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Warnings) != 0 {
		t.Errorf("unexpected preview warnings: %+v", preview.Warnings)
	}
	if counts, ok := findItemCounts(preview.Sections, SectionProviders, KindProviders); !ok || counts.Created != 1 {
		t.Errorf("preview provider counts = %+v (ok=%v)", counts, ok)
	}

	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import merge: err=%v failure=%+v", err, result.Failure)
	}
	if _, err := target.tokens.Validate(ctx, createdToken.Token); err != nil {
		t.Errorf("imported token must validate: %v", err)
	}
	if _, err := target.tokens.Validate(ctx, extraToken.Token); err != nil {
		t.Errorf("merge mode must keep existing extra token: %v", err)
	}

	// Second import in merge mode must be idempotent (unchanged, no creations).
	repeat, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || repeat.Failure != nil {
		t.Fatalf("repeat import: err=%v failure=%+v", err, repeat.Failure)
	}
	if counts, ok := findItemCounts(repeat.Sections, SectionProviders, KindProviders); !ok || counts.Created != 0 || counts.Unchanged != 1 {
		t.Errorf("repeat provider counts = %+v (ok=%v)", counts, ok)
	}

	// Restore mode removes extra items absent from the backup.
	restoreResult, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportRestore})
	if err != nil || restoreResult.Failure != nil {
		t.Fatalf("import restore: err=%v failure=%+v", err, restoreResult.Failure)
	}
	if counts, ok := findItemCounts(restoreResult.Sections, SectionTokens, KindTokens); !ok || counts.Removed != 1 {
		t.Errorf("restore token counts = %+v (ok=%v), want 1 removed", counts, ok)
	}
	if _, err := target.tokens.Validate(ctx, extraToken.Token); !errors.Is(err, apierrors.ErrUnauthorized) {
		t.Errorf("extra token should be removed in restore mode, got %v", err)
	}
}

func TestImportWarningsForMissingReferencesAndPluginConflicts(t *testing.T) {
	t.Parallel()
	source := newDataStack(t)
	ctx := context.Background()

	pluginProvider, _ := installCustomProvider(t, source, "acme")
	poolProvider := &models.ProviderInstance{
		ID:      "custom:pooled",
		Name:    "pooled",
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://example.test/v1", "proxy": map[string]any{"pool": "missing-pool"}},
	}
	content := &backupContent{
		createdAt:     source.database.Handle.NowFunc(),
		routerVersion: "1.0.0",
		sections:      []Section{SectionProviders, SectionVirtualModels, SectionTokens},
		secrets:       SecretsPlain,
		providers: []backupProvider{
			{instance: poolProvider},
			{instance: &models.ProviderInstance{ID: "missing-type-p", Name: "MissingType", TypeKey: "no-such-plugin"}},
		},
		virtualModels: []*models.VirtualModel{{
			ID:     "vm-1",
			Name:   "vm-with-missing",
			Models: []models.VirtualModelEntry{{ModelID: "absent/model"}, {ModelID: models.ModelId(pluginProvider.ID + "/gpt-4o")}},
		}},
		tokens: []*models.RouterToken{{
			ID:        "tok-1",
			Name:      "tok",
			TokenHash: "hash-tok-1",
			Rules: models.AccessRules{
				AllowedProviders:   []string{"absent"},
				AllowedCredentials: []string{"absent-cred"},
			},
		}},
	}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}

	target := newDataStack(t)
	preview, err := target.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	codes := map[WarningCode]bool{}
	for _, warning := range preview.Warnings {
		codes[warning.Code] = true
	}
	for _, want := range []WarningCode{WarningMissingPlugin, WarningMissingProxyPool, WarningMissingProvider, WarningMissingCredential} {
		if !codes[want] {
			t.Errorf("missing warning %s in %+v", want, preview.Warnings)
		}
	}
}

func TestImportStorePluginSucceeds(t *testing.T) {
	t.Parallel()
	source := newDataStack(t)
	ctx := context.Background()

	storeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`{"plugins":["chat.lua"]}`))
		case "/chat.lua":
			_, _ = w.Write([]byte(mockplugin.Chat().Source))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(storeServer.Close)

	source.repositories.SetHTTPClient(storeServer.Client())
	repo, err := source.repositories.AddRepo(ctx, storeServer.URL+"/index.json")
	if err != nil {
		t.Fatalf("add repo: %v", err)
	}
	if _, err := source.plugins.InstallSQLite(ctx, []byte(mockplugin.Chat().Source), luaplugin.PluginOrigin{RepoID: repo.ID, Path: "llm-router-plugins/chat.lua"}); err != nil {
		t.Fatalf("install store plugin: %v", err)
	}
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target := newDataStack(t)
	target.repositories.SetHTTPClient(storeServer.Client())
	if err := target.repositories.Restore(&pluginrepo.RepoRecord{
		ID: repo.ID, Kind: repo.Kind, IndexURL: storeServer.URL + "/index.json", SourceURL: repo.SourceURL, AddedAt: repo.AddedAt,
	}); err != nil {
		t.Fatalf("restore repo: %v", err)
	}
	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("store import: err=%v failure=%+v", err, result.Failure)
	}
}

func TestImportStorePluginUpdatedPermissionsSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	serveUpdated := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`{"plugins":["chat.lua"]}`))
		case "/chat.lua":
			if serveUpdated {
				_, _ = w.Write([]byte(strings.NewReplacer(`version = "1.0.0"`, `version = "1.0.1"`, `hosts = { "example.com" }`, `hosts = { "other.example" }`).Replace(mockplugin.Chat().Source)))
				return
			}
			_, _ = w.Write([]byte(mockplugin.Chat().Source))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	source := newDataStack(t)
	source.repositories.SetHTTPClient(server.Client())
	repo, err := source.repositories.AddRepo(ctx, server.URL+"/index.json")
	if err != nil {
		t.Fatalf("add repo: %v", err)
	}
	if _, err := source.plugins.InstallSQLite(ctx, []byte(mockplugin.Chat().Source), luaplugin.PluginOrigin{RepoID: repo.ID, Path: "llm-router-plugins/chat.lua"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	serveUpdated = true
	target := newDataStack(t)
	target.repositories.SetHTTPClient(server.Client())
	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import with changed store permissions failed: err=%v failure=%+v", err, result.Failure)
	}
	installed, err := target.plugins.GetSQLite(ctx, "llm-router/chat-mock")
	if err != nil || installed.Version != "1.0.1" {
		t.Fatalf("installed = %+v, err=%v, want version 1.0.1", installed, err)
	}
}

func TestClearAndPurgeProvider(t *testing.T) {
	t.Parallel()
	stack := newDataStack(t)
	ctx := context.Background()

	if _, err := stack.plugins.InstallSQLite(ctx, []byte(mockplugin.Chat().Source), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	customProvider, _ := installCustomProvider(t, stack, "purge-me")
	if err := stack.virtuals.Create(ctx, &models.VirtualModel{
		Name:   "vm-to-clear",
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(customProvider.ID + "/gpt-4o")}},
	}); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	if _, err := stack.tokens.Create(ctx, token.CreateOptions{
		Name:  "tok-to-clear",
		Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true},
	}); err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Purge custom provider removes it completely; purging missing returns ErrNotFound.
	if err := stack.service.PurgeProvider(ctx, customProvider.ID); err != nil {
		t.Fatalf("purge custom provider: %v", err)
	}
	if _, err := stack.providers.Get(ctx, customProvider.ID); !errors.Is(err, apierrors.ErrNotFound) {
		t.Errorf("purged custom provider should be gone, got %v", err)
	}
	if err := stack.service.PurgeProvider(ctx, "no-such-provider"); !errors.Is(err, apierrors.ErrNotFound) {
		t.Errorf("purge missing: want ErrNotFound, got %v", err)
	}

	// Purging a plugin-backed default provider restores the default row.
	if err := stack.service.PurgeProvider(ctx, "mockplugin-chat"); err != nil {
		t.Fatalf("purge plugin provider: %v", err)
	}
	if _, err := stack.providers.Get(ctx, "mockplugin-chat"); err != nil {
		t.Errorf("default plugin provider row must be restored after purge: %v", err)
	}
	if err := stack.service.ClearCache(ctx); err != nil {
		t.Errorf("clear cache: %v", err)
	}
}

func TestLegacyBackupIgnoresDockerAndDiscoveredProxies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := newDataStack(t)

	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	manifest := Manifest{
		Format:        backupFormat,
		Version:       backupFormatVersion,
		RouterVersion: "1.0.0",
		Sections:      []Section{SectionSettings, "docker", "discovered_proxies"},
		Secrets:       SecretsManifest{Mode: SecretsNone},
	}
	if err := writeJSONEntry(writer, manifestFileName, manifest); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := writeJSONEntry(writer, dataFileName, map[string]any{
		"settings":           map[string]any{"models_filter": "enabled"},
		"docker":             map[string]any{"endpoint": "unix:///var/run/docker.sock"},
		"discovered_proxies": map[string]any{"version": 1, "proxies": []any{}},
	}); err != nil {
		t.Fatalf("write data: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	preview, err := target.service.Preview(ctx, buffer.Bytes(), "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview legacy archive: %v", err)
	}
	if len(preview.Backup.Sections) != 1 || preview.Backup.Sections[0] != SectionSettings {
		t.Fatalf("legacy sections = %v, want only [settings]", preview.Backup.Sections)
	}
	result, err := target.service.Import(ctx, buffer.Bytes(), "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import legacy archive: err=%v failure=%+v", err, result.Failure)
	}
}

func TestImportPluginConflictAndOlderVersionWarnings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := newDataStack(t)

	// Install v2.0.0 of mockplugin-chat on target.
	newerSource := strings.Replace(mockplugin.Chat().Source, `version = "1.0.0"`, `version = "2.0.0"`, 1)
	if _, err := target.plugins.InstallSQLite(ctx, []byte(newerSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install v2 plugin: %v", err)
	}

	// Backup has v1.0.0 of the same plugin (older) plus a different plugin ID claiming the same type key.
	conflictSource := strings.Replace(mockplugin.Chat().Source, `id = "llm-router/chat-mock"`, `id = "llm-router/conflict-chat"`, 1)
	content := &backupContent{
		createdAt:     target.database.Handle.NowFunc(),
		routerVersion: "1.0.0",
		sections:      []Section{SectionPlugins},
		secrets:       SecretsNone,
		plugins: []backupPlugin{
			{
				entry:  pluginEntry{ID: "llm-router/chat-mock", Version: "1.0.0", TypeKeys: []string{"mockplugin-chat"}},
				source: []byte(mockplugin.Chat().Source),
			},
			{
				entry:  pluginEntry{ID: "llm-router/conflict-chat", Version: "1.0.0", TypeKeys: []string{"mockplugin-chat"}},
				source: []byte(conflictSource),
			},
		},
	}
	codec, manifest, err := newExportSecrets(SecretsNone, "")
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}

	preview, err := target.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	codes := map[WarningCode]bool{}
	for _, w := range preview.Warnings {
		codes[w.Code] = true
	}
	if !codes[WarningOlderPlugin] {
		t.Errorf("expected WarningOlderPlugin in %+v", preview.Warnings)
	}
	if !codes[WarningPluginTypeTaken] {
		t.Errorf("expected WarningPluginTypeTaken in %+v", preview.Warnings)
	}
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMode("invalid")}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("invalid mode: want ErrInvalidInput, got %v", err)
	}
}

func TestImportReplacePreservesNetworkProvider(t *testing.T) {
	ctx := context.Background()
	source := newDataStack(t)
	if _, err := source.providers.Create(ctx, provider.CreateOptions{Name: "Custom", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.com/v1"}}); err != nil {
		t.Fatalf("create custom: %v", err)
	}
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target := newDataStack(t)
	if err := target.providers.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("ensure network-backed provider: %v", err)
	}
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportRestore}); err != nil {
		t.Fatalf("restore import: %v", err)
	}
	if _, err := target.providers.Get(ctx, "kiro"); err != nil {
		t.Fatalf("network-backed provider must be preserved after replace import: %v", err)
	}
}

// Network-backed rows travel in backups, so the rules that name them
// survive a restore on a router that is not in the network yet.
func TestBackupCarriesNetworkBackedProvider(t *testing.T) {
	ctx := context.Background()
	source := newDataStack(t)
	if err := source.providers.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("ensure network-backed provider: %v", err)
	}
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	target := newDataStack(t)
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge}); err != nil {
		t.Fatalf("import: %v", err)
	}
	restored, err := target.providers.Get(ctx, "kiro")
	if err != nil || restored.TypeKey != provider.TypeNetwork {
		t.Fatalf("restored = %+v, err=%v, want the network-backed row", restored, err)
	}
}

func TestImportPreFourBackupSkipsIncompatiblePluginsAndKeepsOrphans(t *testing.T) {
	ctx := context.Background()
	target := newDataStack(t)
	if err := target.repositories.EnsureBuiltinRepos(); err != nil {
		t.Fatalf("seed builtin repos: %v", err)
	}
	builtinRepos, err := target.repositories.List()
	if err != nil || len(builtinRepos) == 0 {
		t.Fatalf("list builtin repos: %v (len=%d)", err, len(builtinRepos))
	}

	legacySource := []byte("-- @plugin_api 2.0.0\nllm_router.register({ id = 'legacy' })\n")
	content := &backupContent{
		routerVersion: "3.3.1",
		sections:      []Section{SectionSettings, SectionPlugins, SectionProviders},
		secrets:       SecretsPlain,
		settings:      &models.RouterConfiguration{DisableTelemetry: true, ModelsFilter: "enabled"},
		repositories: []*pluginrepo.RepoRecord{{
			ID:        "index/legacy-official",
			Kind:      pluginrepo.RepoKindIndex,
			SourceURL: builtinRepos[0].SourceURL,
			IndexURL:  "https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json",
		}},
		plugins: []backupPlugin{{
			entry: pluginEntry{
				ID:       "TheSlopMachine/Legacy",
				Version:  "2.0.0",
				TypeKeys: []string{"legacy"},
				Origin:   luaplugin.PluginOrigin{Manual: true},
			},
			source: legacySource,
		}},
		providers: []backupProvider{
			{
				instance: &models.ProviderInstance{ID: "legacy", Name: "Legacy", TypeKey: "legacy"},
				credentials: []*models.Credential{{
					ID:         "legacy-cred-1",
					ProviderID: "legacy",
					Label:      "Saved Legacy Key",
					Data:       map[string]any{"api_key": "sk-legacy-secret"},
				}},
			},
			{
				instance: &models.ProviderInstance{ID: "custom:demo", Name: "Demo", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.test/v1"}},
				credentials: []*models.Credential{{
					ID:         "custom-cred-1",
					ProviderID: "custom:demo",
					Label:      "Custom Key",
					Data:       map[string]any{"api_key": "sk-custom-secret"},
				}},
			},
		},
	}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("export secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}

	preview, err := target.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	codes := map[WarningCode]bool{}
	for _, warning := range preview.Warnings {
		codes[warning.Code] = true
	}
	if !codes[WarningIncompatiblePlugin] || !codes[WarningMissingPlugin] {
		t.Fatalf("warnings = %+v, want incompatible_plugin and missing_plugin", preview.Warnings)
	}

	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.Failure != nil {
		t.Fatalf("import failed unexpectedly: %+v", result.Failure)
	}
	if _, err := target.providers.Get(ctx, "custom:demo"); err != nil {
		t.Fatalf("custom provider missing after import: %v", err)
	}
	orphans, err := target.credentials.ListOrphans(ctx)
	if err != nil {
		t.Fatalf("list orphans: %v", err)
	}
	if len(orphans) != 1 || orphans[0].ID != "legacy-cred-1" || orphans[0].ProviderID != "legacy" {
		t.Fatalf("orphans = %+v, want legacy-cred-1 preserved for legacy", orphans)
	}

	repreview, err := target.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("re-preview: %v", err)
	}
	for _, section := range repreview.Sections {
		for _, item := range section.Items {
			if section.Section == SectionSettings && item.Kind == KindSettings && item.Updated != 0 {
				t.Fatalf("settings re-preview reported updated=%d, want 0", item.Updated)
			}
			if section.Section == SectionPlugins && item.Kind == KindRepositories && item.Created != 0 {
				t.Fatalf("repositories re-preview reported created=%d, want 0", item.Created)
			}
		}
	}
}

func TestImportPreFourStorePluginsSkipOrMatchNormalizedInstalled(t *testing.T) {
	ctx := context.Background()
	legacyRepoID := "index/https-raw-githubusercontent-com-theslopmachine-llm-router-store--80dc9c77"
	content := &backupContent{
		routerVersion: "1.2",
		sections:      []Section{SectionPlugins, SectionProviders},
		secrets:       SecretsPlain,
		repositories: []*pluginrepo.RepoRecord{{
			ID:        legacyRepoID,
			Kind:      pluginrepo.RepoKindIndex,
			SourceURL: "https://github.com/TheSlopMachine/llm-router-store",
			IndexURL:  "https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json",
		}},
		plugins: []backupPlugin{{
			entry: pluginEntry{
				ID:       "TheSlopMachine/Cerebras",
				Version:  "1.0.2",
				TypeKeys: []string{"cerebras"},
				Origin:   luaplugin.PluginOrigin{RepoID: legacyRepoID, Path: "llm-router-plugins/cerebras.lua"},
			},
		}},
		providers: []backupProvider{{
			instance: &models.ProviderInstance{ID: "cerebras", Name: "Cerebras", TypeKey: "cerebras"},
			credentials: []*models.Credential{{
				ID:         "cerebras-key-1",
				ProviderID: "cerebras",
				Label:      "Main Key",
				Data:       map[string]any{"api_key": "sk-cerebras-secret"},
			}},
		}},
	}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("export secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}

	// Case 1: Fresh 4.0 router with no plugins installed and unreachable store
	// skips the missing/unreachable plugin with warnings and preserves its
	// credentials as orphans without leaving a dangling provider row.
	fresh := newDataStack(t)
	if err := fresh.repositories.EnsureBuiltinRepos(); err != nil {
		t.Fatalf("seed builtin repos: %v", err)
	}
	fresh.repositories.SetHTTPClient(&http.Client{Transport: failingRoundTripper{}})
	preview, err := fresh.service.Preview(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("preview fresh: %v", err)
	}
	codes := map[WarningCode]bool{}
	for _, warning := range preview.Warnings {
		codes[warning.Code] = true
	}
	if !codes[WarningIncompatiblePlugin] || !codes[WarningMissingPlugin] {
		t.Fatalf("fresh warnings = %+v, want incompatible_plugin and missing_plugin", preview.Warnings)
	}
	result, err := fresh.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("import fresh: %v", err)
	}
	if result.Failure != nil {
		t.Fatalf("import fresh failed: %+v", result.Failure)
	}
	resultCodes := map[WarningCode]bool{}
	for _, warning := range result.Warnings {
		resultCodes[warning.Code] = true
	}
	if !resultCodes[WarningStorePluginUnavailable] || !resultCodes[WarningMissingPlugin] {
		t.Fatalf("fresh result warnings = %+v, want store_plugin_unavailable and missing_plugin", result.Warnings)
	}
	if _, err := fresh.providers.Get(ctx, "cerebras"); err == nil {
		t.Fatal("dangling cerebras provider row must not be created when plugin was skipped")
	}
	orphans, err := fresh.credentials.ListOrphans(ctx)
	if err != nil || len(orphans) != 1 || orphans[0].ID != "cerebras-key-1" {
		t.Fatalf("fresh orphans = %+v, err=%v", orphans, err)
	}

	// Case 2: 4.0 router with the lowercase API 3.0 plugin already installed matches it
	// (even in restore mode) and restores the provider and credential cleanly.
	installed := newDataStack(t)
	if err := installed.repositories.EnsureBuiltinRepos(); err != nil {
		t.Fatalf("seed builtin repos: %v", err)
	}
	cerebrasV3 := []byte(`
local plugin = require("plugin")
plugin.manifest {
  id = "theslopmachine/cerebras",
  name = "Cerebras",
  version = "3.0.0",
  api = "3.0",
  hosts = { "api.cerebras.ai" },
}
plugin.provider("cerebras", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	if _, err := installed.plugins.Install(ctx, luaplugin.InstallRequest{
		Source: cerebrasV3,
		Origin: luaplugin.PluginOrigin{Manual: true},
	}); err != nil {
		t.Fatalf("install v3 cerebras: %v", err)
	}
	restoreResult, err := installed.service.Import(ctx, archive, "", ImportOptions{Mode: ImportRestore})
	if err != nil {
		t.Fatalf("import restore with installed v3: %v", err)
	}
	if restoreResult.Failure != nil {
		t.Fatalf("import restore failed: %+v", restoreResult.Failure)
	}
	if _, err := installed.plugins.GetSQLite(ctx, "theslopmachine/cerebras"); err != nil {
		t.Fatalf("installed v3 plugin was removed on restore: %v", err)
	}
	if _, err := installed.providers.Get(ctx, "cerebras"); err != nil {
		t.Fatalf("cerebras provider missing after restore: %v", err)
	}
	creds, err := installed.credentials.ListAll(ctx)
	if err != nil || len(creds) != 1 || creds[0].ID != "cerebras-key-1" {
		t.Fatalf("restored credentials = %+v, err=%v", creds, err)
	}
}

type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network unreachable")
}

type stubRepositoryBackend struct {
	RepositoryBackend
	files            []pluginrepo.RepoFile
	listErr          error
	latest           map[string]pluginrepo.RepoVersion
	latestErr        map[string]error
	sources          map[string][]byte
	fetchErr         map[string]error
	commitFetchCount int
}

func (s *stubRepositoryBackend) ListPluginFiles(ctx context.Context, identifier string) ([]pluginrepo.RepoFile, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.files, nil
}

func (s *stubRepositoryBackend) LatestCompatible(
	ctx context.Context,
	identifier, path string,
	resolvePermissions func(context.Context, luaplugin.PluginOrigin, luaplugin.Permissions) (luaplugin.Permissions, error),
) (pluginrepo.RepoVersion, error) {
	if err := s.latestErr[path]; err != nil {
		return pluginrepo.RepoVersion{}, err
	}
	if ver, ok := s.latest[path]; ok {
		return ver, nil
	}
	return pluginrepo.RepoVersion{RepoID: identifier, Path: path, Error: "not found"}, nil
}

func (s *stubRepositoryBackend) FetchFile(ctx context.Context, identifier, path string) ([]byte, error) {
	return s.FetchFileAtCommit(ctx, identifier, path, "")
}

func (s *stubRepositoryBackend) FetchFileAtCommit(ctx context.Context, identifier, path, commit string) ([]byte, error) {
	s.commitFetchCount++
	key := path + "@" + commit
	if err := s.fetchErr[key]; err != nil {
		return nil, err
	}
	if src, ok := s.sources[key]; ok {
		return src, nil
	}
	return nil, errors.New("file not found")
}

func TestImportStorePluginAutoInstallsLatestCompatibleAndFallsBack(t *testing.T) {
	ctx := context.Background()
	const legacyAPI2Source = `--- @plugin Helper
--- @author alice
--- @version 1.0.0
--- @plugin_api 2.4.0
llm_router.register("helper", {})
`
	const latestAPI3Source = `
local plugin = require("plugin")
plugin.manifest {
  id = "alice/helper",
  name = "Helper",
  version = "3.0.0",
  api = "3.0",
  hosts = { "api.helper.example" },
}
plugin.provider("helper", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	const cerebrasAPI3Source = `
local plugin = require("plugin")
plugin.manifest {
  id = "theslopmachine/cerebras",
  name = "Cerebras",
  version = "3.1.0",
  api = "3.0",
  hosts = { "api.cerebras.ai" },
}
plugin.provider("cerebras", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	stack := newDataStack(t)
	if err := stack.repositories.EnsureBuiltinRepos(); err != nil {
		t.Fatalf("seed builtin repos: %v", err)
	}
	builtinRepos, err := stack.repositories.List()
	if err != nil || len(builtinRepos) == 0 {
		t.Fatalf("list builtin repos: %v", err)
	}
	repoID := builtinRepos[0].ID
	stub := &stubRepositoryBackend{
		RepositoryBackend: stack.repositories,
		files: []pluginrepo.RepoFile{
			{Path: "llm-router-plugins/helper-v3.lua"},
			{Path: "llm-router-plugins/cerebras.lua"},
		},
		latest: map[string]pluginrepo.RepoVersion{
			"llm-router-plugins/helper-v3.lua": {
				RepoID:        repoID,
				Path:          "llm-router-plugins/helper-v3.lua",
				CommitHash:    "head-commit",
				PluginID:      "alice/helper",
				Version:       "3.0.0",
				Compatibility: &luaplugin.APICompatibility{Compatible: true, PluginAPI: "3.0.0", RouterAPI: "3.0.0"},
			},
			"llm-router-plugins/cerebras.lua": {
				RepoID:        repoID,
				Path:          "llm-router-plugins/cerebras.lua",
				CommitHash:    "cerebras-commit",
				PluginID:      "theslopmachine/cerebras",
				Version:       "3.1.0",
				Compatibility: &luaplugin.APICompatibility{Compatible: true, PluginAPI: "3.0.0", RouterAPI: "3.0.0"},
			},
		},
		sources: map[string][]byte{
			"llm-router-plugins/helper.lua@old-api2-commit":   []byte(legacyAPI2Source),
			"llm-router-plugins/helper-v3.lua@head-commit":    []byte(latestAPI3Source),
			"llm-router-plugins/cerebras.lua@cerebras-commit": []byte(cerebrasAPI3Source),
		},
	}
	stack.service.dependencies.Repositories = stub

	legacyRepoID := "index/legacy-official"
	content := &backupContent{
		routerVersion: "3.3.1",
		sections:      []Section{SectionPlugins, SectionProviders},
		secrets:       SecretsPlain,
		repositories: []*pluginrepo.RepoRecord{{
			ID:       legacyRepoID,
			Kind:     pluginrepo.RepoKindIndex,
			IndexURL: "https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json",
		}},
		plugins: []backupPlugin{
			{
				entry: pluginEntry{
					ID:       "alice/helper",
					Version:  "1.0.0",
					TypeKeys: []string{"helper"},
					Origin:   luaplugin.PluginOrigin{RepoID: legacyRepoID, Path: "llm-router-plugins/helper.lua", Commit: "old-api2-commit"},
				},
			},
			{
				entry: pluginEntry{
					ID:       "TheSlopMachine/Cerebras",
					Version:  "1.0.2",
					TypeKeys: []string{"cerebras"},
					Origin:   luaplugin.PluginOrigin{RepoID: legacyRepoID, Path: "llm-router-plugins/cerebras.lua"},
				},
			},
			{
				entry: pluginEntry{
					ID:       "TheSlopMachine/OpenCode-Free",
					Version:  "6.7.2",
					TypeKeys: []string{"opencode-free"},
					Origin:   luaplugin.PluginOrigin{RepoID: legacyRepoID, Path: "llm-router-plugins/opencode-free.lua"},
				},
			},
		},
		providers: []backupProvider{
			{
				instance: &models.ProviderInstance{ID: "helper", Name: "Helper", TypeKey: "helper"},
				credentials: []*models.Credential{{
					ID:         "helper-key",
					ProviderID: "helper",
					Label:      "Helper Key",
					Data:       map[string]any{"api_key": "sk-helper"},
				}},
			},
			{
				instance: &models.ProviderInstance{ID: "cerebras", Name: "Cerebras", TypeKey: "cerebras"},
				credentials: []*models.Credential{{
					ID:         "cerebras-key",
					ProviderID: "cerebras",
					Label:      "Cerebras Key",
					Data:       map[string]any{"api_key": "sk-cerebras"},
				}},
			},
			{
				instance: &models.ProviderInstance{ID: "opencode-free", Name: "OpenCode Free", TypeKey: "opencode-free"},
				credentials: []*models.Credential{{
					ID:         "opencode-free-key",
					ProviderID: "opencode-free",
					Label:      "OpenCode Free Key",
					Data:       map[string]any{"api_key": "sk-old"},
				}},
			},
			{
				instance: &models.ProviderInstance{ID: "custom:ok", Name: "Custom", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.test/v1"}},
			},
		},
	}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("export secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}

	result, err := stack.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import: err=%v failure=%+v", err, result.Failure)
	}
	if _, err := stack.plugins.GetSQLite(ctx, "alice/helper"); err != nil {
		t.Fatalf("expected fallback install of alice/helper: %v", err)
	}
	if _, err := stack.plugins.GetSQLite(ctx, "theslopmachine/cerebras"); err != nil {
		t.Fatalf("expected legacy auto-install of theslopmachine/cerebras: %v", err)
	}
	if _, err := stack.providers.Get(ctx, "custom:ok"); err != nil {
		t.Fatalf("expected custom provider restored: %v", err)
	}
	if _, err := stack.providers.Get(ctx, "opencode-free"); err == nil {
		t.Fatal("dangling opencode-free provider row must not be created")
	}
	orphans, err := stack.credentials.ListOrphans(ctx)
	if err != nil || len(orphans) != 1 || orphans[0].ID != "opencode-free-key" {
		t.Fatalf("orphans = %+v, err=%v, want only opencode-free-key", orphans, err)
	}
	warningCodes := map[WarningCode]bool{}
	for _, warning := range result.Warnings {
		warningCodes[warning.Code] = true
	}
	if !warningCodes[WarningStorePluginUnavailable] || !warningCodes[WarningMissingPlugin] {
		t.Fatalf("warnings = %+v, want store_plugin_unavailable and missing_plugin", result.Warnings)
	}
}

func TestImportGenOnePluginIDMatchesInstalledOnRestore(t *testing.T) {
	ctx := context.Background()
	stack := newDataStack(t)
	cerebrasV3 := []byte(`
local plugin = require("plugin")
plugin.manifest {
  id = "theslopmachine/cerebras",
  name = "Cerebras",
  version = "3.0.0",
  api = "3.0",
  hosts = { "api.cerebras.ai" },
}
plugin.provider("cerebras", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	if _, err := stack.plugins.Install(ctx, luaplugin.InstallRequest{Source: cerebrasV3, Origin: luaplugin.PluginOrigin{Manual: true}}); err != nil {
		t.Fatalf("install cerebras v3: %v", err)
	}
	content := &backupContent{
		routerVersion: "0.9.0",
		sections:      []Section{SectionPlugins, SectionProviders},
		secrets:       SecretsPlain,
		plugins: []backupPlugin{{
			entry: pluginEntry{
				ID:       "manual/TheSlopMachine/Cerebras",
				Version:  "1.0.0",
				TypeKeys: []string{"cerebras"},
				Origin:   luaplugin.PluginOrigin{Manual: true},
			},
			source: []byte("--- @plugin Cerebras\n--- @author TheSlopMachine\n--- @plugin_api 1.5\n"),
		}},
		providers: []backupProvider{{
			instance: &models.ProviderInstance{ID: "cerebras", Name: "Cerebras", TypeKey: "cerebras"},
		}},
	}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("export secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write archive: %v", err)
	}
	result, err := stack.service.Import(ctx, archive, "", ImportOptions{Mode: ImportRestore})
	if err != nil || result.Failure != nil {
		t.Fatalf("restore: err=%v failure=%+v", err, result.Failure)
	}
	if _, err := stack.plugins.GetSQLite(ctx, "theslopmachine/cerebras"); err != nil {
		t.Fatalf("gen 1 id should keep matching installed plugin on restore: %v", err)
	}
	if _, err := stack.providers.Get(ctx, "cerebras"); err != nil {
		t.Fatalf("cerebras provider missing: %v", err)
	}
}

func TestImportLegacyArchiveWithPermissionsDigestFieldReadsCleanly(t *testing.T) {
	ctx := context.Background()
	stack := newDataStack(t)
	archive := buildRawZip(t, map[string]string{
		manifestFileName: `{"format":"llm-router-backup","version":2,"router_version":"3.3.1","sections":["plugins"],"secrets":{"mode":"none"}}`,
		dataFileName: `{
			"repositories":[{"id":"index/legacy","kind":"index","index_url":"https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json"}],
			"plugins":[{"id":"TheSlopMachine/Cerebras","version":"1.0.0","type_keys":["cerebras"],"origin":{"repo_id":"index/legacy","path":"llm-router-plugins/cerebras.lua"},"permissions_digest":"old-digest"}]
		}`,
	})
	stack.repositories.SetHTTPClient(&http.Client{Transport: failingRoundTripper{}})
	result, err := stack.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import legacy archive with permissions_digest: err=%v failure=%+v", err, result.Failure)
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Code != WarningStorePluginUnavailable {
		t.Fatalf("warnings = %+v, want single store_plugin_unavailable", result.Warnings)
	}
}

func findClearStats(stats []ClearStats, category ClearCategory) (ClearStats, bool) {
	for _, entry := range stats {
		if entry.Category == category {
			return entry, true
		}
	}
	return ClearStats{}, false
}

func newClearStack(t *testing.T) (*dataStack, *budgets.Service, *metrics.Service, *events.Service) {
	t.Helper()
	stack := newDataStack(t)
	stack.plugins.SetOnTypesRemoved(stack.providers.DeleteByTypes)
	logger := slog.New(slog.DiscardHandler)
	metricsService := metrics.New(stack.database, logger)
	budgetsService := budgets.New(stack.database, metricsService, logger)
	eventsService, err := events.New(stack.database, 7)
	if err != nil {
		t.Fatalf("new events service: %v", err)
	}
	stack.service = NewGorm(Dependencies{
		Providers:     stack.providers,
		Credentials:   stack.credentials,
		Virtual:       stack.virtuals,
		Tokens:        stack.tokens,
		ModelInfo:     stack.modelInfo,
		Plugins:       stack.plugins,
		Repositories:  stack.repositories,
		Proxy:         stack.proxies,
		Settings:      stack.settings,
		Budgets:       budgetsService,
		Metrics:       metricsService,
		Events:        eventsService,
		RouterVersion: "1.2.3",
		Logger:        logger,
	})
	return stack, budgetsService, metricsService, eventsService
}

func TestClearRejectsUnknownCategory(t *testing.T) {
	stack, _, _, _ := newClearStack(t)
	err := stack.service.Clear(context.Background(), ClearCategory("settings"))
	if !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("Clear(settings) = %v, want ErrInvalidInput", err)
	}
}

func TestClearCategoriesAndCounts(t *testing.T) {
	ctx := context.Background()
	stack, budgetsService, metricsService, eventsService := newClearStack(t)

	// Token
	if _, err := stack.tokens.Create(ctx, token.CreateOptions{Name: "tok", Rules: models.AccessRules{AllowAllModels: true}}); err != nil {
		t.Fatalf("create token: %v", err)
	}
	// Custom provider + active credential + orphan credential
	custom, _ := installCustomProvider(t, stack, "Clear Custom")
	if err := stack.credentials.Restore(ctx, &models.Credential{ID: "orphan-1", ProviderID: "removed-provider", Label: "orphan", Data: map[string]any{"api_key": "k"}}); err != nil {
		t.Fatalf("seed orphan credential: %v", err)
	}
	// Manual and managed virtual models
	if err := stack.virtuals.Restore(ctx, &models.VirtualModel{ID: "manual-vm", Name: "Manual", Models: []models.VirtualModelEntry{{ModelID: models.ModelId(custom.ID + "/m")}}}); err != nil {
		t.Fatalf("seed manual virtual model: %v", err)
	}
	endpointSlug := "chat"
	now := time.Now().UTC()
	managedVM := record.VirtualModel{
		ID:                  "managed-vm",
		Name:                "Managed",
		NameKey:             "managed",
		ManagedProviderID:   &custom.ID,
		ManagedEndpointSlug: &endpointSlug,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := query.Create(ctx, stack.database.Handle, &managedVM); err != nil {
		t.Fatalf("seed managed virtual model: %v", err)
	}
	// Plugin + custom repo + builtin repo
	if err := stack.repositories.EnsureBuiltinRepos(); err != nil {
		t.Fatalf("ensure builtin repos: %v", err)
	}
	if err := stack.repositories.Restore(&pluginrepo.RepoRecord{ID: "custom/repo", Kind: pluginrepo.RepoKindIndex, IndexURL: "https://example.com/index.json"}); err != nil {
		t.Fatalf("restore custom repo: %v", err)
	}
	pluginSource := []byte(`local plugin = require("plugin")
plugin.manifest { id = "tester/clear-plugin", name = "Clear Plugin", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("clear-type", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	if _, err := stack.plugins.Install(ctx, luaplugin.InstallRequest{Source: pluginSource, Origin: luaplugin.PluginOrigin{Manual: true}}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	if err := stack.providers.SyncDefaultProviders(ctx); err != nil {
		t.Fatalf("sync default providers: %v", err)
	}
	if err := stack.credentials.Restore(ctx, &models.Credential{ID: "plugin-cred", ProviderID: "clear-type", Label: "plugin key", Data: map[string]any{"api_key": "pk"}}); err != nil {
		t.Fatalf("seed plugin credential: %v", err)
	}
	// Budget, metric, event
	if _, err := budgetsService.Create(ctx, budgets.Input{Name: "Monthly", AmountUSD: 10, Period: "month"}); err != nil {
		t.Fatalf("create budget: %v", err)
	}
	metricsService.RecordRequest(models.MetricEvent{Timestamp: time.Now().UTC(), ProviderID: custom.ID, Model: "m", TokensInput: 5})
	metricsService.Start()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		count, _ := metricsService.CountBuckets(ctx)
		if count > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(metricsService.Stop)
	if err := eventsService.Append(ctx, time.Now().UTC(), events.SeverityInfo, "hello", map[string]string{"k": "v"}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	stats, err := stack.service.ClearStats(ctx)
	if err != nil {
		t.Fatalf("ClearStats: %v", err)
	}
	expectCount := func(category ClearCategory, want int) {
		t.Helper()
		entry, ok := findClearStats(stats, category)
		if !ok || entry.Count != want {
			t.Fatalf("ClearStats[%s] = (%+v, %v), want count %d", category, entry, ok, want)
		}
	}
	expectCount(ClearTokens, 1)
	expectCount(ClearCredentials, 3)   // custom + plugin + orphan
	expectCount(ClearVirtualModels, 1) // manual only
	expectCount(ClearProviders, 2)     // custom + clear-type
	expectCount(ClearPlugins, 2)       // 1 plugin + 1 custom repo
	expectCount(ClearBudgets, 1)
	expectCount(ClearMetrics, 1)
	expectCount(ClearEvents, 1)

	// Clearing virtual models removes only manual rows.
	if err := stack.service.Clear(ctx, ClearVirtualModels); err != nil {
		t.Fatalf("Clear(virtual_models): %v", err)
	}
	remainingVMs, err := stack.virtuals.List(ctx)
	if err != nil {
		t.Fatalf("list virtual models: %v", err)
	}
	if len(remainingVMs) != 1 || remainingVMs[0].ID != "managed-vm" {
		t.Fatalf("remaining virtual models = %+v, want only managed-vm", remainingVMs)
	}

	// Clearing plugins keeps plugin provider credentials as orphans and preserves builtin repos.
	if err := stack.service.Clear(ctx, ClearPlugins); err != nil {
		t.Fatalf("Clear(plugins): %v", err)
	}
	repos, err := stack.repositories.List()
	if err != nil {
		t.Fatalf("list repos: %v", err)
	}
	for _, repo := range repos {
		if !repo.Builtin {
			t.Fatalf("non-builtin repo %q survived Clear(plugins)", repo.ID)
		}
	}
	orphans, err := stack.credentials.ListOrphans(ctx)
	if err != nil {
		t.Fatalf("list orphans: %v", err)
	}
	hasPluginOrphan := false
	for _, orphan := range orphans {
		if orphan.ID == "plugin-cred" {
			hasPluginOrphan = true
		}
	}
	if !hasPluginOrphan {
		t.Fatalf("orphans = %+v, want plugin-cred preserved as orphan", orphans)
	}

	// Clearing credentials deletes active AND orphan credentials.
	if err := stack.service.Clear(ctx, ClearCredentials); err != nil {
		t.Fatalf("Clear(credentials): %v", err)
	}
	if active, err := stack.credentials.ListAll(ctx); err != nil || len(active) != 0 {
		t.Fatalf("active credentials after clear = %d, %v; want 0", len(active), err)
	}
	if orphansAfter, err := stack.credentials.ListOrphans(ctx); err != nil || len(orphansAfter) != 0 {
		t.Fatalf("orphan credentials after clear = %d, %v; want 0", len(orphansAfter), err)
	}

	// Clear tokens, budgets, metrics, events.
	for _, category := range []ClearCategory{ClearTokens, ClearBudgets, ClearMetrics, ClearEvents} {
		if err := stack.service.Clear(ctx, category); err != nil {
			t.Fatalf("Clear(%s): %v", category, err)
		}
	}
	if tokens, err := stack.tokens.List(ctx); err != nil || len(tokens) != 0 {
		t.Fatalf("tokens after clear = %d, %v; want 0", len(tokens), err)
	}
	if got := budgetsService.List(); len(got) != 0 {
		t.Fatalf("budgets after clear = %d; want 0", len(got))
	}
	if count, err := metricsService.CountBuckets(ctx); err != nil || count != 0 {
		t.Fatalf("metrics after clear = %d, %v; want 0", count, err)
	}
	if count, err := eventsService.Count(ctx); err != nil || count != 0 {
		t.Fatalf("events after clear = %d, %v; want 0", count, err)
	}
}
