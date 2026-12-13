// Package datamanagement owns router backups (export, import preview,
// import), the record counts of the data page and the clearing of a
// section. It owns no tables and issues no storage statements: every read
// and write goes through the owning service behind a narrow interface.
package datamanagement

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	stdErrors "errors"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	configsvc "github.com/TheSlopMachine/llm-router/internal/services/config"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// ProviderBackend is the provider surface backups and clears need.
type ProviderBackend interface {
	Get(ctx context.Context, identifier string) (*models.ProviderInstance, error)
	List(ctx context.Context) ([]*models.ProviderInstance, error)
	Restore(ctx context.Context, instance *models.ProviderInstance) error
	Delete(ctx context.Context, identifier string) error
	SyncDefaultProviders(ctx context.Context) error
}

// CredentialBackend is the credential surface backups need.
type CredentialBackend interface {
	ListAll(ctx context.Context) ([]*models.Credential, error)
	Restore(ctx context.Context, credential *models.Credential) error
	Delete(ctx context.Context, identifier string) error
}

// VirtualBackend is the virtual model surface backups and clears need.
type VirtualBackend interface {
	List(ctx context.Context) ([]*models.VirtualModel, error)
	Restore(ctx context.Context, virtualModel *models.VirtualModel) error
	Delete(ctx context.Context, identifier string) error
	ProviderVirtualBackup(ctx context.Context, providerID string) (virtual.ProviderVirtualBackup, error)
	RestoreProviderVirtualSettings(ctx context.Context, providerID string, backup virtual.ProviderVirtualBackup) error
}

// TokenBackend is the router token surface backups and clears need.
type TokenBackend interface {
	List(ctx context.Context) ([]*models.RouterToken, error)
	Restore(ctx context.Context, token *models.RouterToken) error
	Delete(ctx context.Context, identifier string) error
}

// PluginBackend is the plugin surface backups and clears need. Storage rows
// cascade from the plugin delete in the owning service.
type PluginBackend interface {
	ListSQLite(ctx context.Context) ([]*luaplugin.PluginRecord, error)
	InstallSQLite(ctx context.Context, source []byte, origin luaplugin.PluginOrigin) (*luaplugin.PluginRecord, error)
	SetDisabled(ctx context.Context, pluginID string, disabled bool) (*luaplugin.PluginRecord, error)
	DeleteSQLite(ctx context.Context, pluginID string) error
}

// RepositoryBackend is the plugin store repository surface backups and
// clears need. FetchFile downloads a store plugin an import installs.
type RepositoryBackend interface {
	List() ([]*pluginrepo.RepoRecord, error)
	Restore(repository *pluginrepo.RepoRecord) error
	Remove(identifier string) error
	FetchFile(ctx context.Context, identifier, path string) ([]byte, error)
	FetchFileAtCommit(ctx context.Context, identifier, path, commit string) ([]byte, error)
}

// ModelInfoBackend is the model override surface backups need.
type ModelInfoBackend interface {
	ListOverrides(ctx context.Context, providerID string) ([]*models.ModelOverride, error)
	SetOverride(ctx context.Context, override models.ModelOverride) error
	DeleteOverride(ctx context.Context, providerID, modelName string) error
}

// ProxyBackend is the proxy surface backups and clears need.
type ProxyBackend interface {
	DataCounts(ctx context.Context) (pools, proxies int, err error)
	ExportPools(ctx context.Context) (*models.ProxyPoolsBundle, error)
	ImportPools(ctx context.Context, bundle *models.ProxyPoolsBundle) error
	DeleteCustomPool(ctx context.Context, identifier string) error
	ClearPools(ctx context.Context) error
	ExportProxies(ctx context.Context) (*models.DiscoveredProxiesBundle, error)
	ImportProxies(ctx context.Context, bundle *models.DiscoveredProxiesBundle) error
	ClearProxies(ctx context.Context) error
}

// DockerBackend is the Docker settings surface backups need.
type DockerBackend interface {
	Backup(ctx context.Context) (dockerhost.Backup, error)
	PutConnection(ctx context.Context, update dockerhost.ConnectionUpdate, objects dockerhost.HostObjects) (dockerhost.ConnectionSettings, error)
	PutRegistryCredential(ctx context.Context, host string, update dockerhost.RegistryCredentialUpdate) (dockerhost.RegistryCredential, error)
	DeleteRegistryCredential(ctx context.Context, host string) error
}

// SettingsBackend is the instance settings surface backups need.
type SettingsBackend interface {
	GetSettings(ctx context.Context) (models.RouterConfiguration, error)
	PutSettings(ctx context.Context, configuration models.RouterConfiguration) error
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
	_ DockerBackend     = (*dockerhost.Service)(nil)
	_ SettingsBackend   = (*configsvc.Service)(nil)
)

// Dependencies are the services the data service works through. A nil
// plugin, repository, proxy, Docker or settings backend makes its sections
// unavailable: exports and imports of them fail, counts leave them out.
type Dependencies struct {
	Providers     ProviderBackend
	Credentials   CredentialBackend
	Virtual       VirtualBackend
	Tokens        TokenBackend
	ModelInfo     ModelInfoBackend
	Plugins       PluginBackend
	Repositories  RepositoryBackend
	Proxy         ProxyBackend
	Docker        DockerBackend
	Settings      SettingsBackend
	RouterVersion string
	Logger        *slog.Logger
}

// GormService runs backups, counts and clears over its dependencies.
// Construction performs no I/O.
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

// requireSections fails when a section's backend is missing.
func (s *GormService) requireSections(sections []Section) error {
	for _, section := range sections {
		available := true
		switch section {
		case SectionSettings:
			available = s.dependencies.Settings != nil
		case SectionDocker:
			available = s.dependencies.Docker != nil
		case SectionPlugins:
			available = s.dependencies.Plugins != nil && s.dependencies.Repositories != nil
		case SectionProxy, SectionDiscoveredProxies:
			available = s.dependencies.Proxy != nil
		}
		if !available {
			return fmt.Errorf("%s: %w", section, errSectionUnavailable)
		}
	}
	return nil
}

// SectionStats is one section on the data page: its record count, the
// sections an export of it carries along, whether it exists only in a
// backup with secrets, and whether the page clears it.
type SectionStats struct {
	Section      Section   `json:"section"`
	Count        int       `json:"count"`
	Requires     []Section `json:"requires"`
	NeedsSecrets bool      `json:"needs_secrets"`
	Clearable    bool      `json:"clearable"`
}

// Stats counts the records of every available section. A failed count
// fails the call.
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
			Requires:     append([]Section{}, sectionRequirements[section]...),
			NeedsSecrets: slices.Contains(secretSections, section),
			Clearable:    slices.Contains(ClearableSections, section),
		})
		return nil
	}
	if s.dependencies.Settings != nil {
		if err := add(SectionSettings, 1, nil); err != nil {
			return nil, err
		}
	}
	if s.dependencies.Docker != nil {
		backup, err := s.dependencies.Docker.Backup(ctx)
		count := len(backup.Registries)
		if backup.Connection.Endpoint != "" {
			count++
		}
		if err := add(SectionDocker, count, err); err != nil {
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
	if s.requireSections([]Section{SectionPlugins}) == nil {
		plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
		if err := add(SectionPlugins, len(plugins), err); err != nil {
			return nil, err
		}
	}
	if s.dependencies.Proxy != nil {
		pools, proxies, err := s.dependencies.Proxy.DataCounts(ctx)
		if err := add(SectionProxy, pools, err); err != nil {
			return nil, err
		}
		if err := add(SectionDiscoveredProxies, proxies, nil); err != nil {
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

// ClearableSections are the sections the data page clears.
var ClearableSections = []Section{SectionPlugins, SectionProxy, SectionProviders, SectionVirtualModels, SectionTokens, SectionDiscoveredProxies}

// Clear deletes every record of a section. Clearing providers restores the
// default provider rows of the served types; clearing plugins keeps the
// built-in repositories.
func (s *GormService) Clear(ctx context.Context, section Section) error {
	if err := s.requireSections([]Section{section}); err != nil {
		return err
	}
	var err error
	switch section {
	case SectionProviders:
		err = stdErrors.Join(s.deleteProviders(ctx), s.restoreDefaultProviders(ctx))
	case SectionVirtualModels:
		err = s.clearVirtualModels(ctx)
	case SectionPlugins:
		err = s.clearPlugins(ctx)
	case SectionTokens:
		err = s.clearTokens(ctx)
	case SectionProxy:
		err = s.dependencies.Proxy.ClearPools(ctx)
	case SectionDiscoveredProxies:
		err = s.dependencies.Proxy.ClearProxies(ctx)
	default:
		return fmt.Errorf("section %q cannot be cleared: %w", section, apierrors.ErrInvalidInput)
	}
	if err != nil {
		s.log().Error("Clear section fails", "subsystem", string(section), "error", err)
		return err
	}
	s.log().Info("Clear section completed", "subsystem", string(section))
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
// cascade from the provider foreign keys.
func (s *GormService) deleteProviderData(ctx context.Context, identifier string) error {
	if err := s.dependencies.Providers.Delete(ctx, identifier); err != nil {
		s.log().Error("Purge provider fails", "subsystem", "providers", "provider_id", identifier, "error", err)
		return err
	}
	s.log().Info("Purge provider completed", "subsystem", "providers", "provider_id", identifier)
	return nil
}

// deleteProviders deletes every provider instance with its data.
func (s *GormService) deleteProviders(ctx context.Context) error {
	providers, err := s.dependencies.Providers.List(ctx)
	if err != nil {
		return err
	}
	for _, instance := range providers {
		if err := s.deleteProviderData(ctx, instance.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *GormService) clearVirtualModels(ctx context.Context) error {
	virtualModels, err := s.dependencies.Virtual.List(ctx)
	if err != nil {
		return err
	}
	for _, virtualModel := range virtualModels {
		if err := s.dependencies.Virtual.Delete(ctx, virtualModel.ID); err != nil {
			return err
		}
	}
	return nil
}

// clearPlugins deletes every plugin and every repository except the
// built-in ones.
func (s *GormService) clearPlugins(ctx context.Context) error {
	plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
	if err != nil {
		return err
	}
	for _, plugin := range plugins {
		if err := s.dependencies.Plugins.DeleteSQLite(ctx, plugin.ID); err != nil {
			return err
		}
	}
	repositories, err := s.dependencies.Repositories.List()
	if err != nil {
		return err
	}
	for _, repository := range repositories {
		if repository.Builtin {
			continue
		}
		if err := s.dependencies.Repositories.Remove(repository.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *GormService) clearTokens(ctx context.Context) error {
	tokens, err := s.dependencies.Tokens.List(ctx)
	if err != nil {
		return err
	}
	for _, tokenRecord := range tokens {
		if err := s.dependencies.Tokens.Delete(ctx, tokenRecord.ID); err != nil {
			return err
		}
	}
	return nil
}
