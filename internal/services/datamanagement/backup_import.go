package datamanagement

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// Preview reads a backup and reports what an import with the options would
// do. It writes nothing.
func (s *GormService) Preview(ctx context.Context, archive []byte, password string, options ImportOptions) (*ImportPreview, error) {
	content, plan, err := s.prepareImport(ctx, archive, password, options)
	if err != nil {
		return nil, err
	}
	return &ImportPreview{Backup: content.info(), Sections: plan.counts(len(plan.steps)), Warnings: plan.warnings}, nil
}

// Import applies a backup. The plan is the one Preview reports, built again
// from the current state. Steps run in restore order and stop at the first
// failure, which the result names. Every step keeps stable identifiers, so a
// repeated import of the same file changes nothing that is already in place.
func (s *GormService) Import(ctx context.Context, archive []byte, password string, options ImportOptions) (*ImportResult, error) {
	content, plan, err := s.prepareImport(ctx, archive, password, options)
	if err != nil {
		return nil, err
	}
	result := &ImportResult{}
	done := 0
	for _, step := range plan.steps {
		if step.run != nil {
			if err := step.run(ctx); err != nil {
				s.log().Error("Backup import stopped", "subsystem", string(step.section), "detail", step.item, "error", err)
				result.Failure = &ImportFailure{Section: step.section, Kind: step.kind, Item: step.item, Error: err.Error()}
				break
			}
		}
		done++
	}
	if slices.Contains(plan.sections, SectionPlugins) || slices.Contains(plan.sections, SectionProviders) {
		if err := s.restoreDefaultProviders(ctx); err != nil && result.Failure == nil {
			result.Failure = &ImportFailure{Section: SectionProviders, Kind: KindProviders, Error: err.Error()}
		}
	}
	result.Sections = plan.counts(done)
	s.log().Info("Backup imported", "subsystem", "backup", "operation", "import", "count", done, "version", content.routerVersion)
	return result, nil
}

func (s *GormService) prepareImport(ctx context.Context, archive []byte, password string, options ImportOptions) (*backupContent, *importPlan, error) {
	content, err := readBackupArchive(archive, password)
	if err != nil {
		return nil, nil, err
	}
	if options.Mode != ImportMerge && options.Mode != ImportRestore {
		return nil, nil, fmt.Errorf("unknown import mode %q: %w", options.Mode, apierrors.ErrInvalidInput)
	}
	sections := content.sections
	if len(options.Sections) > 0 {
		for _, section := range options.Sections {
			if !content.has(section) {
				return nil, nil, fmt.Errorf("the backup has no section %q: %w", section, apierrors.ErrInvalidInput)
			}
		}
		sections = orderedSections(options.Sections)
	}
	if err := s.requireSections(sections); err != nil {
		return nil, nil, err
	}
	planner := &importPlanner{service: s, content: content, restore: options.Mode == ImportRestore, plan: &importPlan{sections: sections, warnings: []ImportWarning{}}}
	if err := planner.build(ctx); err != nil {
		s.log().Error("Backup import plan failed", "error", err)
		return nil, nil, err
	}
	return content, planner.plan, nil
}

type stepAction int

const (
	actionCreate stepAction = iota
	actionUpdate
	actionUnchanged
	actionRemove
)

// importStep is one change of an import. run is nil when nothing changes.
// count is the number of items the step covers.
type importStep struct {
	section Section
	kind    ItemKind
	action  stepAction
	item    string
	count   int
	run     func(ctx context.Context) error
}

type importPlan struct {
	sections []Section
	steps    []importStep
	warnings []ImportWarning
}

// counts sums the first done steps per section and kind. Every planned
// section is listed, also one without steps.
func (plan *importPlan) counts(done int) []SectionCounts {
	result := make([]SectionCounts, 0, len(plan.sections))
	for _, section := range plan.sections {
		counts := SectionCounts{Section: section, Items: []ItemCounts{}}
		for index, step := range plan.steps {
			if step.section != section {
				continue
			}
			position := slices.IndexFunc(counts.Items, func(item ItemCounts) bool { return item.Kind == step.kind })
			if position < 0 {
				counts.Items = append(counts.Items, ItemCounts{Kind: step.kind})
				position = len(counts.Items) - 1
			}
			if index >= done {
				continue
			}
			item := &counts.Items[position]
			switch step.action {
			case actionCreate:
				item.Created += step.count
			case actionUpdate:
				item.Updated += step.count
			case actionUnchanged:
				item.Unchanged += step.count
			case actionRemove:
				item.Removed += step.count
			}
		}
		result = append(result, counts)
	}
	return result
}

// importPlanner builds the plan section by section. Each section records
// what exists after it, so later sections drop references to what will be
// missing.
type importPlanner struct {
	service *GormService
	content *backupContent
	restore bool
	plan    *importPlan

	servedTypes   []string
	poolIDs       []string
	providerIDs   []string
	credentialIDs []string
	// credentialMap maps a backup credential ID to the stored one it lands on.
	credentialMap map[string]string
}

func (planner *importPlanner) dependencies() Dependencies {
	return planner.service.dependencies
}

func (planner *importPlanner) includes(section Section) bool {
	return slices.Contains(planner.plan.sections, section)
}

func (planner *importPlanner) step(section Section, kind ItemKind, action stepAction, item string, run func(ctx context.Context) error) {
	if action == actionUnchanged {
		run = nil
	}
	planner.plan.steps = append(planner.plan.steps, importStep{section: section, kind: kind, action: action, item: item, count: 1, run: run})
}

func (planner *importPlanner) warn(section Section, code WarningCode, item, target string) {
	planner.plan.warnings = append(planner.plan.warnings, ImportWarning{Section: section, Code: code, Item: item, Target: target})
}

func (planner *importPlanner) build(ctx context.Context) error {
	planner.credentialMap = map[string]string{}
	builders := []struct {
		section Section
		build   func(ctx context.Context) error
		skip    func(ctx context.Context) error
	}{
		{SectionSettings, planner.planSettings, nil},
		{SectionDocker, planner.planDocker, nil},
		{SectionPlugins, planner.planPlugins, planner.keepPlugins},
		{SectionProxy, planner.planProxy, planner.keepProxy},
		{SectionProviders, planner.planProviders, planner.keepProviders},
		{SectionVirtualModels, planner.planVirtualModels, nil},
		{SectionTokens, planner.planTokens, nil},
		{SectionDiscoveredProxies, planner.planDiscoveredProxies, nil},
	}
	for _, builder := range builders {
		run := builder.skip
		if planner.includes(builder.section) {
			run = builder.build
		}
		if run == nil {
			continue
		}
		if err := run(ctx); err != nil {
			return fmt.Errorf("plan %s: %w", builder.section, err)
		}
	}
	return nil
}

// sameJSON compares two values by their JSON encoding: maps of decoded and
// stored configuration compare equal whatever their Go number types.
func sameJSON(left, right any) bool {
	leftBytes, leftError := json.Marshal(left)
	rightBytes, rightError := json.Marshal(right)
	return leftError == nil && rightError == nil && bytes.Equal(leftBytes, rightBytes)
}

func changeAction(exists, same bool) stepAction {
	switch {
	case !exists:
		return actionCreate
	case same:
		return actionUnchanged
	default:
		return actionUpdate
	}
}

// ─────────────────────────────────────────────
// Settings and Docker
// ─────────────────────────────────────────────

func (planner *importPlanner) planSettings(ctx context.Context) error {
	if planner.content.settings == nil {
		return nil
	}
	current, err := planner.dependencies().Settings.GetSettings(ctx)
	if err != nil {
		return err
	}
	current.ProxyMaxChecks, current.ProxyEnabled, current.ProxyPoolEnabled = nil, nil, nil
	settings := *planner.content.settings
	settings.ProxyMaxChecks, settings.ProxyEnabled, settings.ProxyPoolEnabled = nil, nil, nil
	planner.step(SectionSettings, KindSettings, changeAction(true, sameJSON(current, settings)), "settings", func(ctx context.Context) error {
		return planner.dependencies().Settings.PutSettings(ctx, settings)
	})
	return nil
}

func (planner *importPlanner) planDocker(ctx context.Context) error {
	backup := planner.content.docker
	if backup == nil {
		return nil
	}
	current, err := planner.dependencies().Docker.Backup(ctx)
	if err != nil {
		return err
	}
	connection := backup.Connection
	compared := current.Connection
	if !planner.content.hasSecrets() {
		compared.TLSCA, compared.TLSCertificate, compared.TLSKey, compared.SSHPrivateKey, compared.SSHPassphrase = nil, nil, nil, nil, nil
	}
	planner.step(SectionDocker, KindDockerConnection, changeAction(true, sameJSON(compared, connection)), connection.Endpoint, func(ctx context.Context) error {
		_, err := planner.dependencies().Docker.PutConnection(ctx, connection)
		return err
	})
	if !planner.content.hasSecrets() {
		return nil
	}
	for _, registry := range backup.Registries {
		index := slices.IndexFunc(current.Registries, func(stored dockerhost.RegistryBackup) bool { return stored.Host == registry.Host })
		action := changeAction(index >= 0, index >= 0 && current.Registries[index] == registry)
		planner.step(SectionDocker, KindRegistries, action, registry.Host, func(ctx context.Context) error {
			_, err := planner.dependencies().Docker.PutRegistryCredential(ctx, registry.Host, dockerhost.RegistryCredentialUpdate{Username: registry.Username, Secret: registry.Secret})
			return err
		})
	}
	if planner.restore {
		for _, stored := range current.Registries {
			if !slices.ContainsFunc(backup.Registries, func(registry dockerhost.RegistryBackup) bool { return registry.Host == stored.Host }) {
				planner.step(SectionDocker, KindRegistries, actionRemove, stored.Host, func(ctx context.Context) error {
					return planner.dependencies().Docker.DeleteRegistryCredential(ctx, stored.Host)
				})
			}
		}
	}
	return nil
}

// ─────────────────────────────────────────────
// Plugins
// ─────────────────────────────────────────────

// keepPlugins records the stored plugin types when the plugins section is
// not imported.
func (planner *importPlanner) keepPlugins(ctx context.Context) error {
	if !planner.includes(SectionProviders) {
		return nil
	}
	plugins, err := planner.dependencies().Plugins.ListSQLite(ctx)
	if err != nil {
		return err
	}
	for _, plugin := range plugins {
		planner.servedTypes = append(planner.servedTypes, plugin.TypeKeys...)
	}
	return nil
}

func (planner *importPlanner) planPlugins(ctx context.Context) error {
	repositories, err := planner.dependencies().Repositories.List()
	if err != nil {
		return err
	}
	for _, repository := range planner.content.repositories {
		exists := slices.ContainsFunc(repositories, func(stored *pluginrepo.RepoRecord) bool { return stored.IndexURL == repository.IndexURL })
		planner.step(SectionPlugins, KindRepositories, changeAction(exists, true), repository.IndexURL, func(context.Context) error {
			return planner.dependencies().Repositories.Restore(repository)
		})
	}
	plugins, err := planner.dependencies().Plugins.ListSQLite(ctx)
	if err != nil {
		return err
	}
	for _, plugin := range planner.content.plugins {
		planner.servedTypes = append(planner.servedTypes, plugin.entry.TypeKeys...)
		index := slices.IndexFunc(plugins, func(stored *luaplugin.PluginRecord) bool { return stored.ID == plugin.entry.ID })
		if index < 0 {
			planner.step(SectionPlugins, KindPlugins, actionCreate, plugin.entry.ID, planner.installPlugin(plugin, false))
			continue
		}
		stored := plugins[index]
		sameSource := bytes.Equal(stored.Source, plugin.source)
		if !sameSource && !planner.restore {
			if order, err := luaplugin.CompareVersions(plugin.entry.Version, stored.Version); err == nil && order < 0 {
				planner.warn(SectionPlugins, WarningOlderPlugin, plugin.entry.ID, stored.Version)
				planner.servedTypes = append(planner.servedTypes, stored.TypeKeys...)
				planner.step(SectionPlugins, KindPlugins, actionUnchanged, plugin.entry.ID, nil)
				continue
			}
		}
		action := changeAction(true, sameSource && stored.Disabled == plugin.entry.Disabled)
		planner.step(SectionPlugins, KindPlugins, action, plugin.entry.ID, planner.installPlugin(plugin, sameSource))
	}
	for _, stored := range plugins {
		inBackup := slices.ContainsFunc(planner.content.plugins, func(plugin backupPlugin) bool { return plugin.entry.ID == stored.ID })
		switch {
		case inBackup:
		case planner.restore:
			planner.step(SectionPlugins, KindPlugins, actionRemove, stored.ID, func(ctx context.Context) error {
				return planner.dependencies().Plugins.DeleteSQLite(ctx, stored.ID)
			})
		default:
			planner.servedTypes = append(planner.servedTypes, stored.TypeKeys...)
		}
	}
	if planner.restore {
		for _, stored := range repositories {
			if stored.Builtin || slices.ContainsFunc(planner.content.repositories, func(repository *pluginrepo.RepoRecord) bool { return repository.IndexURL == stored.IndexURL }) {
				continue
			}
			planner.step(SectionPlugins, KindRepositories, actionRemove, stored.IndexURL, func(context.Context) error {
				return planner.dependencies().Repositories.Remove(stored.ID)
			})
		}
	}
	return nil
}

// installPlugin installs the backup source unless the stored one is the
// same, then sets the backup's disabled state.
func (planner *importPlanner) installPlugin(plugin backupPlugin, sameSource bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !sameSource {
			installed, err := planner.dependencies().Plugins.InstallSQLite(ctx, plugin.source, plugin.entry.Origin)
			if err != nil {
				return err
			}
			if installed.Disabled == plugin.entry.Disabled {
				return nil
			}
		}
		_, err := planner.dependencies().Plugins.SetDisabled(ctx, plugin.entry.ID, plugin.entry.Disabled)
		return err
	}
}

// ─────────────────────────────────────────────
// Proxy
// ─────────────────────────────────────────────

func (planner *importPlanner) keepProxy(ctx context.Context) error {
	if !planner.includes(SectionProviders) {
		return nil
	}
	bundle, err := planner.dependencies().Proxy.ExportPools(ctx)
	if err != nil {
		return err
	}
	planner.poolIDs = []string{proxypool.BuiltinFreePoolID}
	for _, pool := range bundle.Pools {
		planner.poolIDs = append(planner.poolIDs, pool.ID)
	}
	return nil
}

func (planner *importPlanner) planProxy(ctx context.Context) error {
	backup := planner.content.proxy
	if backup == nil {
		return planner.keepProxy(ctx)
	}
	current, err := planner.dependencies().Proxy.ExportPools(ctx)
	if err != nil {
		return err
	}
	planner.poolIDs = []string{proxypool.BuiltinFreePoolID}
	if backup.Settings != nil {
		settings := *backup.Settings
		planner.step(SectionProxy, KindProxySettings, changeAction(true, sameJSON(current.Settings, &settings)), "proxy", func(ctx context.Context) error {
			return planner.dependencies().Proxy.ImportPools(ctx, &models.ProxyPoolsBundle{Version: models.ProxyDataVersion, Settings: &settings, Pools: []models.CustomProxyPool{}})
		})
	}
	for _, pool := range backup.Pools {
		planner.poolIDs = append(planner.poolIDs, pool.ID)
		index := slices.IndexFunc(current.Pools, func(stored models.CustomProxyPool) bool { return stored.ID == pool.ID })
		same := index >= 0 && current.Pools[index].Name == pool.Name && slices.Equal(current.Pools[index].Entries, pool.Entries)
		planner.step(SectionProxy, KindProxyPools, changeAction(index >= 0, same), pool.Name, func(ctx context.Context) error {
			return planner.dependencies().Proxy.ImportPools(ctx, &models.ProxyPoolsBundle{Version: models.ProxyDataVersion, Pools: []models.CustomProxyPool{pool}})
		})
	}
	for _, stored := range current.Pools {
		if slices.ContainsFunc(backup.Pools, func(pool models.CustomProxyPool) bool { return pool.ID == stored.ID }) {
			continue
		}
		if !planner.restore {
			planner.poolIDs = append(planner.poolIDs, stored.ID)
			continue
		}
		planner.step(SectionProxy, KindProxyPools, actionRemove, stored.Name, func(ctx context.Context) error {
			return planner.dependencies().Proxy.DeleteCustomPool(ctx, stored.ID)
		})
	}
	return nil
}

// ─────────────────────────────────────────────
// Providers
// ─────────────────────────────────────────────

// keepProviders records the stored providers and credentials when the
// providers section is not imported.
func (planner *importPlanner) keepProviders(ctx context.Context) error {
	if !planner.includes(SectionVirtualModels) && !planner.includes(SectionTokens) {
		return nil
	}
	providers, err := planner.dependencies().Providers.List(ctx)
	if err != nil {
		return err
	}
	for _, instance := range providers {
		planner.providerIDs = append(planner.providerIDs, instance.ID)
	}
	credentials, err := planner.dependencies().Credentials.ListAll(ctx)
	if err != nil {
		return err
	}
	for _, credential := range credentials {
		planner.credentialIDs = append(planner.credentialIDs, credential.ID)
	}
	return nil
}

func (planner *importPlanner) planProviders(ctx context.Context) error {
	providers, err := planner.dependencies().Providers.List(ctx)
	if err != nil {
		return err
	}
	credentials, err := planner.dependencies().Credentials.ListAll(ctx)
	if err != nil {
		return err
	}
	planner.providerIDs = []string{provider.TypeVirtual}
	for _, entry := range planner.content.providers {
		instance := *entry.instance
		if instance.TypeKey != provider.TypeCustom && !slices.Contains(planner.servedTypes, instance.TypeKey) {
			planner.warn(SectionProviders, WarningMissingPlugin, instance.Name, instance.TypeKey)
			continue
		}
		planner.providerIDs = append(planner.providerIDs, instance.ID)
		if reference, err := models.ParseProxyPoolRef(instance.Config); err == nil && reference.Pool != "" && !slices.Contains(planner.poolIDs, reference.Pool) {
			planner.warn(SectionProviders, WarningMissingProxyPool, instance.Name, reference.Pool)
			instance.Config = models.WithoutProxyPool(instance.Config)
		}
		index := slices.IndexFunc(providers, func(stored *models.ProviderInstance) bool { return stored.ID == instance.ID })
		var stored *models.ProviderInstance
		if index >= 0 {
			stored = providers[index]
		}
		if err := planner.planProvider(ctx, &instance, stored, entry); err != nil {
			return err
		}
		if planner.content.hasSecrets() {
			if err := planner.planCredentials(entry.credentials, instance.ID, credentials); err != nil {
				return err
			}
		} else {
			for _, credential := range credentials {
				if credential.ProviderID == instance.ID {
					planner.credentialIDs = append(planner.credentialIDs, credential.ID)
				}
			}
		}
	}
	for _, stored := range providers {
		if stored.TypeKey == provider.TypeVirtual || slices.ContainsFunc(planner.content.providers, func(entry backupProvider) bool { return entry.instance.ID == stored.ID }) {
			continue
		}
		if planner.restore {
			planner.step(SectionProviders, KindProviders, actionRemove, stored.Name, func(ctx context.Context) error {
				return planner.service.deleteProviderData(ctx, stored.ID)
			})
			continue
		}
		planner.providerIDs = append(planner.providerIDs, stored.ID)
		for _, credential := range credentials {
			if credential.ProviderID == stored.ID {
				planner.credentialIDs = append(planner.credentialIDs, credential.ID)
			}
		}
	}
	return nil
}

// planProvider plans one provider row with its model overrides and managed
// virtual model switch as one step.
func (planner *importPlanner) planProvider(ctx context.Context, instance, stored *models.ProviderInstance, entry backupProvider) error {
	var storedOverrides []*models.ModelOverride
	storedVirtual := virtual.ProviderVirtualBackup{DisabledEndpoints: []string{}}
	if stored != nil {
		var err error
		if storedOverrides, err = planner.dependencies().ModelInfo.ListOverrides(ctx, stored.ID); err != nil {
			return err
		}
		if storedVirtual, err = planner.dependencies().Virtual.ProviderVirtualBackup(ctx, stored.ID); err != nil {
			return err
		}
	}
	instanceSame := stored != nil && stored.Name == instance.Name && stored.TypeKey == instance.TypeKey &&
		stored.IconURL == instance.IconURL && stored.Disabled == instance.Disabled && sameJSON(stored.Config, instance.Config)
	var changedOverrides []models.ModelOverride
	for _, override := range entry.overrides {
		index := slices.IndexFunc(storedOverrides, func(current *models.ModelOverride) bool { return current.Name == override.Name })
		if index < 0 || !sameJSON(storedOverrides[index], override) {
			changed := *override
			changed.ProviderID = instance.ID
			changedOverrides = append(changedOverrides, changed)
		}
	}
	var removedOverrides []string
	if planner.restore {
		for _, current := range storedOverrides {
			if !slices.ContainsFunc(entry.overrides, func(override *models.ModelOverride) bool { return override.Name == current.Name }) {
				removedOverrides = append(removedOverrides, current.Name)
			}
		}
	}
	virtualSettings := entry.virtualModels
	if virtualSettings.DisabledEndpoints == nil {
		virtualSettings.DisabledEndpoints = []string{}
	}
	virtualSame := storedVirtual.Enabled == virtualSettings.Enabled && sameJSON(sortedCopy(storedVirtual.DisabledEndpoints), sortedCopy(virtualSettings.DisabledEndpoints))
	same := instanceSame && len(changedOverrides) == 0 && len(removedOverrides) == 0 && virtualSame
	planner.step(SectionProviders, KindProviders, changeAction(stored != nil, same), instance.Name, func(ctx context.Context) error {
		if !instanceSame {
			if err := planner.dependencies().Providers.Restore(ctx, instance); err != nil {
				return err
			}
		}
		for _, override := range changedOverrides {
			if err := planner.dependencies().ModelInfo.SetOverride(ctx, override); err != nil {
				return err
			}
		}
		for _, name := range removedOverrides {
			if err := planner.dependencies().ModelInfo.DeleteOverride(ctx, instance.ID, name); err != nil {
				return err
			}
		}
		if !virtualSame {
			return planner.dependencies().Virtual.RestoreProviderVirtualSettings(ctx, instance.ID, virtualSettings)
		}
		return nil
	})
	return nil
}

// planCredentials plans the credentials of one provider. A backup credential
// lands on the stored one with its ID, else on a stored one of the provider
// with the same data, else becomes a new row. Its ID stays unless another
// provider holds it. Matching keeps a repeated import from adding duplicates.
func (planner *importPlanner) planCredentials(backup []*models.Credential, providerID string, stored []*models.Credential) error {
	matched := []string{}
	for _, credential := range backup {
		restored := *credential
		restored.ProviderID = providerID
		index := slices.IndexFunc(stored, func(current *models.Credential) bool { return current.ID == credential.ID })
		if index >= 0 && stored[index].ProviderID != providerID {
			identifier, err := util.GenerateID()
			if err != nil {
				return fmt.Errorf("generate credential identifier: %w", err)
			}
			restored.ID = identifier
			index = -1
		}
		if index < 0 {
			index = slices.IndexFunc(stored, func(current *models.Credential) bool {
				return current.ProviderID == providerID && !slices.Contains(matched, current.ID) && sameJSON(current.Data, credential.Data)
			})
			if index >= 0 {
				restored.ID = stored[index].ID
			}
		}
		planner.credentialMap[credential.ID] = restored.ID
		planner.credentialIDs = append(planner.credentialIDs, restored.ID)
		matched = append(matched, restored.ID)
		same := false
		if index >= 0 {
			current := stored[index]
			same = current.Label == restored.Label && current.Disabled == restored.Disabled && current.Order == restored.Order &&
				sameJSON(current.Data, restored.Data) && sameJSON(current.ExpiresAt, restored.ExpiresAt)
		}
		planner.step(SectionProviders, KindCredentials, changeAction(index >= 0, same), restored.Label, func(ctx context.Context) error {
			return planner.dependencies().Credentials.Restore(ctx, &restored)
		})
	}
	for _, current := range stored {
		if current.ProviderID != providerID || slices.Contains(matched, current.ID) {
			continue
		}
		if !planner.restore {
			planner.credentialIDs = append(planner.credentialIDs, current.ID)
			continue
		}
		planner.step(SectionProviders, KindCredentials, actionRemove, current.Label, func(ctx context.Context) error {
			return planner.dependencies().Credentials.Delete(ctx, current.ID)
		})
	}
	return nil
}

func sortedCopy(values []string) []string {
	copied := append([]string{}, values...)
	slices.Sort(copied)
	return copied
}

// ─────────────────────────────────────────────
// Virtual models and tokens
// ─────────────────────────────────────────────

func (planner *importPlanner) planVirtualModels(ctx context.Context) error {
	stored, err := planner.service.manualVirtualModels(ctx)
	if err != nil {
		return err
	}
	for _, backup := range planner.content.virtualModels {
		if backup.ManagedBy != "" {
			continue
		}
		restored := *backup
		restored.Models = []models.VirtualModelEntry{}
		for _, member := range backup.Models {
			providerID, _, err := member.ModelID.Parse()
			if err != nil || !slices.Contains(planner.providerIDs, providerID) {
				planner.warn(SectionVirtualModels, WarningMissingProvider, backup.Name, providerID)
				continue
			}
			restored.Models = append(restored.Models, member)
		}
		index := slices.IndexFunc(stored, func(current *models.VirtualModel) bool { return current.ID == backup.ID })
		same := index >= 0 && stored[index].Name == restored.Name && stored[index].Description == restored.Description &&
			stored[index].Instruction == restored.Instruction && stored[index].Disabled == restored.Disabled && slices.Equal(stored[index].Models, restored.Models)
		planner.step(SectionVirtualModels, KindVirtualModels, changeAction(index >= 0, same), restored.Name, func(ctx context.Context) error {
			return planner.dependencies().Virtual.Restore(ctx, &restored)
		})
	}
	if planner.restore {
		for _, current := range stored {
			if !slices.ContainsFunc(planner.content.virtualModels, func(backup *models.VirtualModel) bool { return backup.ID == current.ID }) {
				planner.step(SectionVirtualModels, KindVirtualModels, actionRemove, current.Name, func(ctx context.Context) error {
					return planner.dependencies().Virtual.Delete(ctx, current.ID)
				})
			}
		}
	}
	return nil
}

func (planner *importPlanner) planTokens(ctx context.Context) error {
	stored, err := planner.dependencies().Tokens.List(ctx)
	if err != nil {
		return err
	}
	matched := []string{}
	for _, backup := range planner.content.tokens {
		restored := *backup
		restored.Rules = planner.tokenRules(backup.Name, backup.Rules)
		index := slices.IndexFunc(stored, func(current *models.RouterToken) bool { return current.TokenHash == backup.TokenHash })
		if index < 0 {
			index = slices.IndexFunc(stored, func(current *models.RouterToken) bool { return current.ID == backup.ID })
		}
		if index >= 0 {
			restored.ID = stored[index].ID
		}
		matched = append(matched, restored.ID)
		same := index >= 0 && stored[index].Name == restored.Name && stored[index].TokenHash == restored.TokenHash &&
			sameJSON(normalizedRules(stored[index].Rules), normalizedRules(restored.Rules))
		planner.step(SectionTokens, KindTokens, changeAction(index >= 0, same), restored.Name, func(ctx context.Context) error {
			return planner.dependencies().Tokens.Restore(ctx, &restored)
		})
	}
	if planner.restore {
		for _, current := range stored {
			if !slices.Contains(matched, current.ID) {
				planner.step(SectionTokens, KindTokens, actionRemove, current.Name, func(ctx context.Context) error {
					return planner.dependencies().Tokens.Delete(ctx, current.ID)
				})
			}
		}
	}
	return nil
}

// tokenRules maps backup credential IDs to the stored ones and drops the
// providers and credentials that will be missing.
func (planner *importPlanner) tokenRules(tokenName string, rules models.TokenRules) models.TokenRules {
	providerKnown := func(providerID string) bool {
		if slices.Contains(planner.providerIDs, providerID) {
			return true
		}
		planner.warn(SectionTokens, WarningMissingProvider, tokenName, providerID)
		return false
	}
	credentialOf := func(credentialID string) (string, bool) {
		mapped, ok := planner.credentialMap[credentialID]
		if !ok {
			mapped = credentialID
		}
		if slices.Contains(planner.credentialIDs, mapped) {
			return mapped, true
		}
		planner.warn(SectionTokens, WarningMissingCredential, tokenName, credentialID)
		return "", false
	}
	restored := rules
	restored.AllowedProviders = []string{}
	for _, providerID := range rules.AllowedProviders {
		if providerKnown(providerID) {
			restored.AllowedProviders = append(restored.AllowedProviders, providerID)
		}
	}
	restored.AllowedModels = []models.ModelId{}
	for _, modelID := range rules.AllowedModels {
		if providerID, _, err := modelID.Parse(); err == nil && providerKnown(providerID) {
			restored.AllowedModels = append(restored.AllowedModels, modelID)
		}
	}
	restored.AllowedCredentials = []string{}
	for _, credentialID := range rules.AllowedCredentials {
		if mapped, ok := credentialOf(credentialID); ok {
			restored.AllowedCredentials = append(restored.AllowedCredentials, mapped)
		}
	}
	restored.CredentialScopes = []models.CredentialScope{}
	for _, scope := range rules.CredentialScopes {
		if !providerKnown(scope.ProviderID) {
			continue
		}
		restoredScope := models.CredentialScope{ProviderID: scope.ProviderID, All: scope.All, CredentialIDs: []string{}}
		for _, credentialID := range scope.CredentialIDs {
			if mapped, ok := credentialOf(credentialID); ok {
				restoredScope.CredentialIDs = append(restoredScope.CredentialIDs, mapped)
			}
		}
		restored.CredentialScopes = append(restored.CredentialScopes, restoredScope)
	}
	return restored
}

// normalizedRules sorts the lists of token rules for comparison.
func normalizedRules(rules models.TokenRules) models.TokenRules {
	normalized := rules
	normalized.AllowedProviders = sortedCopy(rules.AllowedProviders)
	normalized.AllowedCredentials = sortedCopy(rules.AllowedCredentials)
	normalized.AllowedModels = append([]models.ModelId{}, rules.AllowedModels...)
	slices.Sort(normalized.AllowedModels)
	normalized.CredentialScopes = []models.CredentialScope{}
	for _, scope := range rules.CredentialScopes {
		normalized.CredentialScopes = append(normalized.CredentialScopes, models.CredentialScope{ProviderID: scope.ProviderID, All: scope.All, CredentialIDs: sortedCopy(scope.CredentialIDs)})
	}
	slices.SortFunc(normalized.CredentialScopes, func(left, right models.CredentialScope) int {
		switch {
		case left.ProviderID < right.ProviderID:
			return -1
		case left.ProviderID > right.ProviderID:
			return 1
		}
		return 0
	})
	return normalized
}

// ─────────────────────────────────────────────
// Discovered proxies
// ─────────────────────────────────────────────

// planDiscoveredProxies queues the backup proxies that are not healthy here
// for a check. A restore first drops the discovered proxies.
func (planner *importPlanner) planDiscoveredProxies(ctx context.Context) error {
	backup := planner.content.discoveredProxies
	if backup == nil {
		return nil
	}
	current, err := planner.dependencies().Proxy.ExportProxies(ctx)
	if err != nil {
		return err
	}
	alive := func(url string) bool {
		return slices.ContainsFunc(current.Proxies, func(entry models.ProxyDataEntry) bool { return entry.URL == url })
	}
	inBackup := func(url string) bool {
		return slices.ContainsFunc(backup.Proxies, func(entry models.ProxyDataEntry) bool { return entry.URL == url })
	}
	fresh := models.DiscoveredProxiesBundle{Version: models.ProxyDataVersion, Proxies: []models.ProxyDataEntry{}}
	for _, entry := range backup.Proxies {
		if !alive(entry.URL) {
			fresh.Proxies = append(fresh.Proxies, entry)
		}
	}
	removed := 0
	for _, entry := range current.Proxies {
		if !inBackup(entry.URL) {
			removed++
		}
	}
	queue := func(bundle *models.DiscoveredProxiesBundle) func(ctx context.Context) error {
		return func(ctx context.Context) error { return planner.dependencies().Proxy.ImportProxies(ctx, bundle) }
	}
	add := func(action stepAction, count int, run func(ctx context.Context) error) {
		planner.plan.steps = append(planner.plan.steps, importStep{section: SectionDiscoveredProxies, kind: KindDiscoveredProxies, action: action, item: "proxies", count: count, run: run})
	}
	createRun := queue(&fresh)
	if planner.restore && removed > 0 {
		// Clearing drops the healthy proxies the backup holds too, so the
		// whole backup list goes back into the queue.
		add(actionRemove, removed, func(ctx context.Context) error {
			if err := planner.dependencies().Proxy.ClearProxies(ctx); err != nil {
				return err
			}
			return queue(backup)(ctx)
		})
		createRun = nil
	}
	add(actionUnchanged, len(backup.Proxies)-len(fresh.Proxies), nil)
	if len(fresh.Proxies) > 0 {
		add(actionCreate, len(fresh.Proxies), createRun)
	}
	return nil
}
