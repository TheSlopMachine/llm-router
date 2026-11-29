package datamanagement

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// Export builds a backup archive and returns it with its file name.
func (s *GormService) Export(ctx context.Context, options ExportOptions) ([]byte, string, error) {
	sections, err := exportSections(options)
	if err != nil {
		return nil, "", err
	}
	if err := s.requireSections(sections); err != nil {
		return nil, "", err
	}
	codec, secrets, err := newExportSecrets(options.Secrets, options.Password)
	if err != nil {
		return nil, "", err
	}
	createdAt := time.Now().UTC()
	content := &backupContent{createdAt: createdAt, routerVersion: s.dependencies.RouterVersion, sections: sections, secrets: options.Secrets}
	if err := s.collect(ctx, content, options.ProviderIDs); err != nil {
		s.log().Error("Backup export failed", "error", err)
		return nil, "", err
	}
	archive, err := writeBackupArchive(content, codec, secrets)
	if err != nil {
		s.log().Error("Backup export failed", "error", err)
		return nil, "", err
	}
	s.log().Info("Backup exported", "subsystem", "backup", "operation", "export", "detail", string(options.Secrets), "count", len(sections))
	return archive, "llm-router-backup-" + createdAt.Format("2006-01-02") + ".zip", nil
}

// exportSections resolves the requested sections: provider IDs imply the
// providers section, every section brings the ones it requires, and a backup
// without secrets carries no tokens.
func exportSections(options ExportOptions) ([]Section, error) {
	requested := append([]Section{}, options.Sections...)
	if len(options.ProviderIDs) > 0 {
		requested = append(requested, SectionProviders)
	}
	for _, section := range requested {
		if !slices.Contains(sectionOrder, section) {
			return nil, fmt.Errorf("unknown section %q: %w", section, apierrors.ErrInvalidInput)
		}
		requested = append(requested, sectionRequirements[section]...)
	}
	if options.Secrets == SecretsNone {
		requested = slices.DeleteFunc(requested, func(section Section) bool { return slices.Contains(secretSections, section) })
	}
	sections := orderedSections(requested)
	if len(sections) == 0 {
		return nil, fmt.Errorf("choose at least one section to export: %w", apierrors.ErrInvalidInput)
	}
	return sections, nil
}

// collect reads every section of the content from the services. With
// provider IDs, the plugins and proxy pools follow those providers.
func (s *GormService) collect(ctx context.Context, content *backupContent, providerIDs []string) error {
	var typeKeys, poolIDs []string
	if content.has(SectionProviders) {
		providers, err := s.collectProviders(ctx, providerIDs, content.hasSecrets())
		if err != nil {
			return err
		}
		content.providers = providers
		if len(providerIDs) > 0 {
			typeKeys, poolIDs = []string{}, []string{}
			for _, entry := range providers {
				typeKeys = append(typeKeys, entry.instance.TypeKey)
				if reference, err := models.ParseProxyPoolRef(entry.instance.Config); err == nil && reference.Pool != "" {
					poolIDs = append(poolIDs, reference.Pool)
				}
			}
		}
	}
	if content.has(SectionSettings) {
		settings, err := s.dependencies.Settings.GetSettings(ctx)
		if err != nil {
			return err
		}
		// The proxy switches travel with the proxy section.
		settings.ProxyMaxChecks, settings.ProxyEnabled, settings.ProxyPoolEnabled = nil, nil, nil
		content.settings = &settings
	}
	if content.has(SectionDocker) {
		backup, err := s.dependencies.Docker.Backup(ctx)
		if err != nil {
			return err
		}
		if !content.hasSecrets() {
			backup.Registries = nil
		}
		content.docker = &backup
	}
	if content.has(SectionPlugins) {
		if err := s.collectPlugins(ctx, content, typeKeys); err != nil {
			return err
		}
	}
	if content.has(SectionProxy) {
		bundle, err := s.dependencies.Proxy.ExportPools(ctx)
		if err != nil {
			return err
		}
		if poolIDs != nil {
			bundle.Settings = nil
			bundle.Pools = slices.DeleteFunc(bundle.Pools, func(pool models.CustomProxyPool) bool { return !slices.Contains(poolIDs, pool.ID) })
		}
		content.proxy = bundle
	}
	if content.has(SectionVirtualModels) {
		virtualModels, err := s.manualVirtualModels(ctx)
		if err != nil {
			return err
		}
		content.virtualModels = virtualModels
	}
	if content.has(SectionTokens) {
		tokens, err := s.dependencies.Tokens.List(ctx)
		if err != nil {
			return err
		}
		content.tokens = tokens
	}
	if content.has(SectionDiscoveredProxies) {
		bundle, err := s.dependencies.Proxy.ExportProxies(ctx)
		if err != nil {
			return err
		}
		content.discoveredProxies = bundle
	}
	return nil
}

// collectProviders reads the providers with their credentials, model
// overrides and managed virtual model switch. Empty identifiers mean every
// provider; an unknown identifier fails.
func (s *GormService) collectProviders(ctx context.Context, identifiers []string, withSecrets bool) ([]backupProvider, error) {
	providers, err := s.exportedProviders(ctx)
	if err != nil {
		return nil, err
	}
	if len(identifiers) > 0 {
		selected := make([]*models.ProviderInstance, 0, len(identifiers))
		for _, identifier := range identifiers {
			index := slices.IndexFunc(providers, func(instance *models.ProviderInstance) bool { return instance.ID == identifier })
			if index < 0 {
				return nil, apierrors.NewNotFoundError("provider", identifier)
			}
			selected = append(selected, providers[index])
		}
		providers = selected
	}
	credentialsByProvider := map[string][]*models.Credential{}
	if withSecrets {
		credentials, err := s.dependencies.Credentials.ListAll(ctx)
		if err != nil {
			return nil, err
		}
		for _, credential := range credentials {
			credentialsByProvider[credential.ProviderID] = append(credentialsByProvider[credential.ProviderID], credential)
		}
	}
	entries := make([]backupProvider, 0, len(providers))
	for _, instance := range providers {
		overrides, err := s.dependencies.ModelInfo.ListOverrides(ctx, instance.ID)
		if err != nil {
			return nil, err
		}
		virtualSettings, err := s.dependencies.Virtual.ProviderVirtualBackup(ctx, instance.ID)
		if err != nil {
			return nil, err
		}
		entries = append(entries, backupProvider{
			instance:      instance,
			credentials:   credentialsByProvider[instance.ID],
			overrides:     overrides,
			virtualModels: virtualSettings,
		})
	}
	return entries, nil
}

// collectPlugins reads the plugins with their sources and the repositories
// they came from. Nil type keys mean every plugin and every repository added
// by hand; otherwise only the plugins serving those types and their
// repositories. Built-in repositories are seeded on every router and stay
// out.
func (s *GormService) collectPlugins(ctx context.Context, content *backupContent, typeKeys []string) error {
	plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
	if err != nil {
		return err
	}
	repositoryIDs := []string{}
	for _, plugin := range plugins {
		if typeKeys != nil && !slices.ContainsFunc(plugin.TypeKeys, func(typeKey string) bool { return slices.Contains(typeKeys, typeKey) }) {
			continue
		}
		content.plugins = append(content.plugins, backupPluginFromRecord(plugin))
		repositoryIDs = append(repositoryIDs, plugin.Origin.RepoID)
	}
	repositories, err := s.dependencies.Repositories.List()
	if err != nil {
		return err
	}
	for _, repository := range repositories {
		if repository.Builtin || (typeKeys != nil && !slices.Contains(repositoryIDs, repository.ID)) {
			continue
		}
		content.repositories = append(content.repositories, repository)
	}
	return nil
}

func backupPluginFromRecord(plugin *luaplugin.PluginRecord) backupPlugin {
	return backupPlugin{
		entry: pluginEntry{
			ID:       plugin.ID,
			Version:  plugin.Version,
			TypeKeys: plugin.TypeKeys,
			Origin:   plugin.Origin,
			Disabled: plugin.Disabled,
		},
		source: plugin.Source,
	}
}
