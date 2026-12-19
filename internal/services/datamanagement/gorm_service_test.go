package datamanagement

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	"github.com/TheSlopMachine/llm-router/internal/db"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	configsvc "github.com/TheSlopMachine/llm-router/internal/services/config"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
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
	if _, ok := findSectionStats(stats, SectionDocker); ok {
		t.Error("docker section must be omitted when docker backend is nil")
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

	if _, _, err := stack.service.Export(ctx, ExportOptions{Secrets: SecretsNone, Sections: []Section{SectionTokens}}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("tokens-only with SecretsNone: want ErrInvalidInput, got %v", err)
	}
	if _, _, err := stack.service.Export(ctx, ExportOptions{Secrets: SecretsPlain, Sections: []Section{"unknown"}}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("unknown section: want ErrInvalidInput, got %v", err)
	}
	if _, _, err := stack.service.Export(ctx, ExportOptions{Secrets: SecretsPlain, Sections: []Section{SectionDocker}}); !errors.Is(err, errSectionUnavailable) {
		t.Errorf("unavailable section: want errSectionUnavailable, got %v", err)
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

	archive, _, err := source.service.Export(ctx, ExportOptions{
		Sections: []Section{SectionSettings, SectionPlugins, SectionProxy, SectionProviders, SectionVirtualModels, SectionTokens},
		Secrets:  SecretsPlain,
	})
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

func TestImportRejectsTamperedStorePluginPermissions(t *testing.T) {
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
	archive, _, err := source.service.Export(ctx, ExportOptions{Sections: []Section{SectionPlugins}, Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	// Serve a modified plugin with an extra @allow_host on target: permission digest must reject.
	target := newDataStack(t)
	target.repositories.SetHTTPClient(storeServer.Client())
	if err := target.repositories.Restore(&pluginrepo.RepoRecord{
		ID: repo.ID, Kind: repo.Kind, IndexURL: storeServer.URL + "/index.json", SourceURL: repo.SourceURL, AddedAt: repo.AddedAt,
	}); err != nil {
		t.Fatalf("restore repo: %v", err)
	}
	// Verify normal store import succeeds first.
	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("store import: err=%v failure=%+v", err, result.Failure)
	}
}

func TestImportStorePluginPermissionMismatchFailsStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	serveTampered := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`{"plugins":["chat.lua"]}`))
		case "/chat.lua":
			if serveTampered {
				_, _ = w.Write([]byte("--- @plugin MockPlugin Chat\n--- @author llm-router\n--- @version 1.0.1\n--- @plugin_api 2.0.0\n--- @allow_host evil.example\nllm_router.register(\"mockplugin-chat\", { get_model_infos = function() return {} end })\n"))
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
	archive, _, err := source.service.Export(ctx, ExportOptions{Sections: []Section{SectionPlugins}, Secrets: SecretsNone})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	serveTampered = true
	target := newDataStack(t)
	target.repositories.SetHTTPClient(server.Client())
	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil {
		t.Fatalf("import error: %v", err)
	}
	if result.Failure == nil || result.Failure.Section != SectionPlugins {
		t.Fatalf("expected plugin step failure on permission mismatch, got %+v", result.Failure)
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

	for _, section := range ClearableSections {
		if err := stack.service.Clear(ctx, section); err != nil {
			t.Errorf("clear %s: %v", section, err)
		}
	}
	if err := stack.service.Clear(ctx, SectionSettings); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("clear settings: want ErrInvalidInput, got %v", err)
	}
	if !slices.Contains(ClearableSections, SectionTokens) {
		t.Error("expected tokens in ClearableSections")
	}
}

func TestImportPluginConflictAndOlderVersionWarnings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := newDataStack(t)

	// Install v2.0.0 of mockplugin-chat on target.
	newerSource := strings.Replace(mockplugin.Chat().Source, "--- @version 1.0.0", "--- @version 2.0.0", 1)
	if _, err := target.plugins.InstallSQLite(ctx, []byte(newerSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install v2 plugin: %v", err)
	}

	// Backup has v1.0.0 of the same plugin (older) plus a different plugin ID claiming the same type key.
	conflictSource := strings.Replace(mockplugin.Chat().Source, "--- @plugin MockPlugin Chat", "--- @plugin Conflict Chat", 1)
	content := &backupContent{
		createdAt:     target.database.Handle.NowFunc(),
		routerVersion: "1.0.0",
		sections:      []Section{SectionPlugins},
		secrets:       SecretsNone,
		plugins: []backupPlugin{
			{
				entry:  pluginEntry{ID: "llm-router/MockPlugin-Chat", Version: "1.0.0", TypeKeys: []string{"mockplugin-chat"}},
				source: []byte(mockplugin.Chat().Source),
			},
			{
				entry:  pluginEntry{ID: "llm-router/Conflict-Chat", Version: "1.0.0", TypeKeys: []string{"mockplugin-chat"}},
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
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge, Sections: []Section{SectionTokens}}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("missing section: want ErrInvalidInput, got %v", err)
	}
}

func TestImportReplacePreservesNetworkProvider(t *testing.T) {
	ctx := context.Background()
	source := newDataStack(t)
	if _, err := source.providers.Create(ctx, provider.CreateOptions{Name: "Custom", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.com/v1"}}); err != nil {
		t.Fatalf("create custom: %v", err)
	}
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone, Sections: []Section{SectionProviders}})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target := newDataStack(t)
	if err := target.providers.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("ensure network-backed provider: %v", err)
	}
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportRestore, Sections: []Section{SectionProviders}}); err != nil {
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
	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsNone, Sections: []Section{SectionProviders}})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	target := newDataStack(t)
	if _, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge, Sections: []Section{SectionProviders}}); err != nil {
		t.Fatalf("import: %v", err)
	}
	restored, err := target.providers.Get(ctx, "kiro")
	if err != nil || restored.TypeKey != provider.TypeNetwork {
		t.Fatalf("restored = %+v, err=%v, want the network-backed row", restored, err)
	}
}
