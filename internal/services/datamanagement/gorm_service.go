// Package datamanagement owns router backups (export, import preview,
// import), orphan credential management, and clearing disposable caches.
// It owns no tables and issues no storage statements: every read and write
// goes through the owning service behind a narrow interface.
package datamanagement

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	stdErrors "errors"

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
)

// ProviderBackend is the provider surface backups and purges need.
type ProviderBackend interface {
	Get(ctx context.Context, identifier string) (*models.ProviderInstance, error)
	List(ctx context.Context) ([]*models.ProviderInstance, error)
	Restore(ctx context.Context, instance *models.ProviderInstance) error
	Delete(ctx context.Context, identifier string) error
	SyncDefaultProviders(ctx context.Context) error
}

// CredentialBackend is the credential surface backups, orphan cleanup, and
// cache clear need.
type CredentialBackend interface {
	ListAll(ctx context.Context) ([]*models.Credential, error)
	ListOrphans(ctx context.Context) ([]models.OrphanCredential, error)
	Restore(ctx context.Context, credential *models.Credential) error
	Delete(ctx context.Context, identifier string) error
	DeleteOrphan(ctx context.Context, identifier string) error
	ClearHealthCache(ctx context.Context) error
}

// VirtualBackend is the virtual model surface backups need.
type VirtualBackend interface {
	List(ctx context.Context) ([]*models.VirtualModel, error)
	Restore(ctx context.Context, virtualModel *models.VirtualModel) error
	Delete(ctx context.Context, identifier string) error
	ProviderVirtualBackup(ctx context.Context, providerID string) (virtual.ProviderVirtualBackup, error)
	RestoreProviderVirtualSettings(ctx context.Context, providerID string, backup virtual.ProviderVirtualBackup) error
}

// TokenBackend is the router token surface backups need.
type TokenBackend interface {
	List(ctx context.Context) ([]*models.RouterToken, error)
	Restore(ctx context.Context, token *models.RouterToken) error
	Delete(ctx context.Context, identifier string) error
}

// PluginBackend is the plugin surface backups and cache clear need. Storage
// rows cascade from the plugin delete in the owning service.
type PluginBackend interface {
	ListSQLite(ctx context.Context) ([]*luaplugin.PluginRecord, error)
	Install(ctx context.Context, request luaplugin.InstallRequest) (*luaplugin.PluginRecord, error)
	ResolvePermissions(ctx context.Context, origin luaplugin.PluginOrigin, requested luaplugin.Permissions) (luaplugin.Permissions, error)
	SetDisabled(ctx context.Context, pluginID string, disabled bool) (*luaplugin.PluginRecord, error)
	DeleteSQLite(ctx context.Context, pluginID string) error
	ClearCache(ctx context.Context) error
}

// RepositoryBackend is the plugin store repository surface backups and
// cache clear need.
type RepositoryBackend interface {
	List() ([]*pluginrepo.RepoRecord, error)
	Restore(repository *pluginrepo.RepoRecord) error
	Remove(identifier string) error
	ListPluginFiles(ctx context.Context, identifier string) ([]pluginrepo.RepoFile, error)
	LatestCompatible(ctx context.Context, identifier, path string, resolvePermissions func(context.Context, luaplugin.PluginOrigin, luaplugin.Permissions) (luaplugin.Permissions, error)) (pluginrepo.RepoVersion, error)
	FetchFile(ctx context.Context, identifier, path string) ([]byte, error)
	FetchFileAtCommit(ctx context.Context, identifier, path, commit string) ([]byte, error)
	ClearCache(ctx context.Context) error
}

// ModelInfoBackend is the model override and cache surface needed here.
type ModelInfoBackend interface {
	ListOverrides(ctx context.Context, providerID string) ([]*models.ModelOverride, error)
	SetOverride(ctx context.Context, override models.ModelOverride) error
	DeleteOverride(ctx context.Context, providerID, modelName string) error
	ClearCache(ctx context.Context) error
}

// ProxyBackend is the proxy surface backups, clears and cache clear need.
type ProxyBackend interface {
	DataCounts(ctx context.Context) (pools, proxies int, err error)
	ExportPools(ctx context.Context) (*models.ProxyPoolsBundle, error)
	ImportPools(ctx context.Context, bundle *models.ProxyPoolsBundle) error
	DeleteCustomPool(ctx context.Context, identifier string) error
	ClearPools(ctx context.Context) error
	ClearProxies(ctx context.Context) error
}

// BudgetsBackend is the budget surface selective clears need.
type BudgetsBackend interface {
	List() []budgets.Status
	Clear(ctx context.Context) error
	Refresh(ctx context.Context) error
}

// MetricsBackend is the metrics surface selective clears need.
type MetricsBackend interface {
	CountBuckets(ctx context.Context) (int64, error)
	Clear(ctx context.Context) error
}

// EventsBackend is the events surface selective clears need.
type EventsBackend interface {
	Count(ctx context.Context) (int64, error)
	Clear(ctx context.Context) error
}

// SettingsBackend is the instance settings surface backups need.
type SettingsBackend interface {
	GetSettings(ctx context.Context) (models.RouterConfiguration, error)
	PutSettings(ctx context.Context, configuration models.RouterConfiguration) error
}

// CacheClearer clears one disposable cache (such as a downloaded dataset).
type CacheClearer interface {
	ClearCache(ctx context.Context) error
}

// Compile-time proof that the services plug into the narrow interfaces.
var (
	_ ProviderBackend   = (*provider.GormService)(nil)
	_ CredentialBackend = (*credential.GormService)(nil)
	_ VirtualBackend    = (*virtual.GormService)(nil)
	_ TokenBackend      = (*token.GormService)(nil)
	_ ModelInfoBackend  = (*modelinfo.GormService)(nil)
	_ PluginBackend     = (*luaplugin.Service)(nil)
	_ RepositoryBackend = (*pluginrepo.Service)(nil)
	_ ProxyBackend      = (*proxypool.Service)(nil)
	_ SettingsBackend   = (*configsvc.Service)(nil)
	_ BudgetsBackend    = (*budgets.Service)(nil)
	_ MetricsBackend    = (*metrics.Service)(nil)
	_ EventsBackend     = (*events.Service)(nil)
)

// Dependencies are the services the data service works through. A nil
// plugin, repository, proxy, settings, budgets, metrics, or events backend
// makes its sections unavailable: exports omit them and counts leave them out.
type Dependencies struct {
	Providers     ProviderBackend
	Credentials   CredentialBackend
	Virtual       VirtualBackend
	Tokens        TokenBackend
	ModelInfo     ModelInfoBackend
	Plugins       PluginBackend
	Repositories  RepositoryBackend
	Proxy         ProxyBackend
	Settings      SettingsBackend
	Budgets       BudgetsBackend
	Metrics       MetricsBackend
	Events        EventsBackend
	Datasets      []CacheClearer
	RouterVersion string
	Logger        *slog.Logger
}

// GormService runs backups, orphan credential management, and cache clears
// over its dependencies. Construction performs no I/O.
type GormService struct {
	dependencies Dependencies
}

// NewGorm constructs the data service.
func NewGorm(dependencies Dependencies) *GormService {
	if dependencies.Logger == nil {
		dependencies.Logger = slog.Default()
	}
	return &GormService{dependencies: dependencies}
}

func (s *GormService) log() *slog.Logger {
	return s.dependencies.Logger
}

// errSectionUnavailable reports a section whose backend is not configured.
var errSectionUnavailable = stdErrors.New("section is not available on this router")

func (s *GormService) sectionAvailable(section Section) bool {
	switch section {
	case SectionSettings:
		return s.dependencies.Settings != nil
	case SectionPlugins:
		return s.dependencies.Plugins != nil && s.dependencies.Repositories != nil
	case SectionProxy:
		return s.dependencies.Proxy != nil
	default:
		return true
	}
}

// requireSections fails when a section's backend is missing.
func (s *GormService) requireSections(sections []Section) error {
	for _, section := range sections {
		if !s.sectionAvailable(section) {
			return fmt.Errorf("%s: %w", section, errSectionUnavailable)
		}
	}
	return nil
}

// SectionStats is one backup section summary: its record count and whether
// it exists only in a backup with secrets.
type SectionStats struct {
	Section      Section `json:"section"`
	Count        int     `json:"count"`
	NeedsSecrets bool    `json:"needs_secrets"`
}

// Stats counts the records of every available backup section.
func (s *GormService) Stats(ctx context.Context) ([]SectionStats, error) {
	statistics := []SectionStats{}
	add := func(section Section, count int, err error) error {
		if err != nil {
			s.log().Error("Section count fails", "subsystem", string(section), "error", err)
			return fmt.Errorf("count %s: %w", section, err)
		}
		statistics = append(statistics, SectionStats{
			Section:      section,
			Count:        count,
			NeedsSecrets: slices.Contains(secretSections, section),
		})
		return nil
	}
	if s.dependencies.Settings != nil {
		if err := add(SectionSettings, 1, nil); err != nil {
			return nil, err
		}
	}
	providers, err := s.exportedProviders(ctx)
	if err := add(SectionProviders, len(providers), err); err != nil {
		return nil, err
	}
	virtualModels, err := s.manualVirtualModels(ctx)
	if err := add(SectionVirtualModels, len(virtualModels), err); err != nil {
		return nil, err
	}
	tokens, err := s.dependencies.Tokens.List(ctx)
	if err := add(SectionTokens, len(tokens), err); err != nil {
		return nil, err
	}
	if s.sectionAvailable(SectionPlugins) {
		plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
		if err := add(SectionPlugins, len(plugins), err); err != nil {
			return nil, err
		}
	}
	if s.dependencies.Proxy != nil {
		pools, _, err := s.dependencies.Proxy.DataCounts(ctx)
		if err := add(SectionProxy, pools, err); err != nil {
			return nil, err
		}
	}
	return orderedStats(statistics), nil
}

func orderedStats(statistics []SectionStats) []SectionStats {
	ordered := make([]SectionStats, 0, len(statistics))
	for _, section := range sectionOrder {
		for _, entry := range statistics {
			if entry.Section == section {
				ordered = append(ordered, entry)
			}
		}
	}
	return ordered
}

// exportedProviders lists the providers a backup carries: every provider
// except the virtual models row each router builds for itself.
// Network-backed rows travel: token rules and virtual members name them.
func (s *GormService) exportedProviders(ctx context.Context) ([]*models.ProviderInstance, error) {
	providers, err := s.dependencies.Providers.List(ctx)
	if err != nil {
		return nil, err
	}
	exported := make([]*models.ProviderInstance, 0, len(providers))
	for _, instance := range providers {
		if instance.TypeKey != provider.TypeVirtual {
			exported = append(exported, instance)
		}
	}
	return exported, nil
}

// manualVirtualModels lists the virtual models a backup carries. Provider
// managed ones are rebuilt by sync from the provider switch.
func (s *GormService) manualVirtualModels(ctx context.Context) ([]*models.VirtualModel, error) {
	all, err := s.dependencies.Virtual.List(ctx)
	if err != nil {
		return nil, err
	}
	manual := make([]*models.VirtualModel, 0, len(all))
	for _, virtualModel := range all {
		if virtualModel.ManagedBy == "" {
			manual = append(manual, virtualModel)
		}
	}
	return manual, nil
}

// ListOrphanCredentials returns stored credentials whose provider instance
// no longer exists.
func (s *GormService) ListOrphanCredentials(ctx context.Context) ([]models.OrphanCredential, error) {
	return s.dependencies.Credentials.ListOrphans(ctx)
}

// DeleteOrphanCredential removes one orphaned credential by identifier.
func (s *GormService) DeleteOrphanCredential(ctx context.Context, identifier string) error {
	return s.dependencies.Credentials.DeleteOrphan(ctx, identifier)
}

// ClearCache wipes every rebuildable cache: discovered proxies, model
// catalog snapshots and re-checks, plugin repository indexes and Git
// objects, credential health verdicts, ephemeral plugin caches, and
// downloaded datasets. Sessions, metrics, events, meters, and durable
// configuration stay intact.
func (s *GormService) ClearCache(ctx context.Context) error {
	var errs []error
	if s.dependencies.Proxy != nil {
		if err := s.dependencies.Proxy.ClearProxies(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear discovered proxies: %w", err))
		}
	}
	if s.dependencies.ModelInfo != nil {
		if err := s.dependencies.ModelInfo.ClearCache(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear model cache: %w", err))
		}
	}
	if s.dependencies.Credentials != nil {
		if err := s.dependencies.Credentials.ClearHealthCache(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear credential health cache: %w", err))
		}
	}
	if s.dependencies.Plugins != nil {
		if err := s.dependencies.Plugins.ClearCache(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear plugin cache: %w", err))
		}
	}
	if s.dependencies.Repositories != nil {
		if err := s.dependencies.Repositories.ClearCache(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear plugin repository cache: %w", err))
		}
	}
	for _, dataset := range s.dependencies.Datasets {
		if dataset == nil {
			continue
		}
		if err := dataset.ClearCache(ctx); err != nil {
			errs = append(errs, fmt.Errorf("clear dataset cache: %w", err))
		}
	}
	if err := stdErrors.Join(errs...); err != nil {
		s.log().Error("Cache clear fails", "subsystem", "cache", "error", err)
		return err
	}
	s.log().Info("Cache cleared", "subsystem", "cache")
	return nil
}

// PurgeProvider removes all data of a provider. The default row of a served
// type is created again with default settings, so a plugin-backed provider
// stays listed and routable; a custom provider has no default row and
// leaves with its data. The default rows are restored after a partial
// failure too.
func (s *GormService) PurgeProvider(ctx context.Context, identifier string) error {
	if _, err := s.dependencies.Providers.Get(ctx, identifier); err != nil {
		return err
	}
	return stdErrors.Join(s.deleteProviderData(ctx, identifier), s.restoreDefaultProviders(ctx))
}

// restoreDefaultProviders creates the default provider rows a delete
// removed. Without it they return only on the next startup or plugin change.
func (s *GormService) restoreDefaultProviders(ctx context.Context) error {
	if err := s.dependencies.Providers.SyncDefaultProviders(ctx); err != nil {
		s.log().Error("Default provider restore fails", "subsystem", "providers", "error", err)
		return err
	}
	return nil
}

// deleteProviderData removes a provider and its data. Credentials, model
// overrides and snapshots, managed virtual models and token join rows
// clear through the provider service.
func (s *GormService) deleteProviderData(ctx context.Context, identifier string) error {
	if err := s.dependencies.Providers.Delete(ctx, identifier); err != nil {
		s.log().Error("Purge provider fails", "subsystem", "providers", "provider_id", identifier, "error", err)
		return err
	}
	s.log().Info("Purge provider completed", "subsystem", "providers", "provider_id", identifier)
	return nil
}
