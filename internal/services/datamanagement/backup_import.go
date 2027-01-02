package datamanagement

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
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

// Import applies a backup in two phases. Settings, repositories and plugins
// run first so later sections plan against the provider types that are
// actually installed; skipped store plugins leave their credentials as orphans.
// Every step keeps stable identifiers, so a repeated import changes nothing
// that is already in place.
func (s *GormService) Import(ctx context.Context, archive []byte, password string, options ImportOptions) (*ImportResult, error) {
	content, sections, err := s.openImport(archive, password, options)
	if err != nil {
		return nil, err
	}
	planner := &importPlanner{
		service:       s,
		content:       content,
		restore:       options.Mode == ImportRestore,
		chosen:        sections,
		credentialMap: map[string]string{},
		plan:          &importPlan{sections: sections, warnings: []ImportWarning{}},
	}
	result := &ImportResult{Warnings: []ImportWarning{}}
	done := 0
	runPending := func() bool {
		for done < len(planner.plan.steps) {
			step := planner.plan.steps[done]
			if step.run != nil {
				if err := step.run(ctx); err != nil {
					s.log().Error("Backup import stopped", "subsystem", string(step.section), "detail", step.item, "error", err)
					result.Failure = &ImportFailure{Section: step.section, Kind: step.kind, Item: step.item, Error: err.Error()}
					return false
				}
			}
			done++
		}
		return true
	}

	ok := true
	if planner.includes(SectionSettings) {
		if err := planner.planSettings(ctx); err != nil {
			s.log().Error("Backup import plan fails", "error", err)
			return nil, fmt.Errorf("plan %s: %w", SectionSettings, err)
		}
		ok = runPending()
	}
	if ok {
		if planner.includes(SectionPlugins) {
			if err := planner.applyPlugins(ctx, result, &done); err != nil {
				s.log().Error("Backup import plan fails", "error", err)
				return nil, fmt.Errorf("plan %s: %w", SectionPlugins, err)
			}
			ok = result.Failure == nil
		} else if err := planner.keepPlugins(ctx); err != nil {
			s.log().Error("Backup import plan fails", "error", err)
			return nil, fmt.Errorf("plan %s: %w", SectionPlugins, err)
		}
	}
	if ok {
		phaseTwo := []struct {
			section Section
			build   func(ctx context.Context) error
			skip    func(ctx context.Context) error
		}{
			{SectionProxy, planner.planProxy, planner.keepProxy},
			{SectionProviders, planner.planProviders, planner.keepProviders},
			{SectionVirtualModels, planner.planVirtualModels, nil},
			{SectionTokens, planner.planTokens, nil},
		}
		for _, builder := range phaseTwo {
			run := builder.skip
			if planner.includes(builder.section) {
				run = builder.build
			}
			if run == nil {
				continue
			}
			if err := run(ctx); err != nil {
				s.log().Error("Backup import plan fails", "error", err)
				return nil, fmt.Errorf("plan %s: %w", builder.section, err)
			}
		}
		runPending()
	}
	if slices.Contains(planner.plan.sections, SectionPlugins) || slices.Contains(planner.plan.sections, SectionProviders) {
		if err := s.restoreDefaultProviders(ctx); err != nil && result.Failure == nil {
			result.Failure = &ImportFailure{Section: SectionProviders, Kind: KindProviders, Error: err.Error()}
		}
	}
	result.Sections = planner.plan.counts(done)
	result.Warnings = planner.plan.warnings
	s.log().Info("Backup imported", "subsystem", "backup", "operation", "import", "count", done, "version", content.routerVersion)
	return result, nil
}

func (s *GormService) openImport(archive []byte, password string, options ImportOptions) (*backupContent, []Section, error) {
	content, err := readBackupArchive(archive, password)
	if err != nil {
		return nil, nil, err
	}
	if options.Mode != ImportMerge && options.Mode != ImportRestore {
		return nil, nil, fmt.Errorf("unknown import mode %q: %w", options.Mode, apierrors.ErrInvalidInput)
	}
	sections := orderedSections(content.sections)
	if err := s.requireSections(sections); err != nil {
		return nil, nil, err
	}
	return content, sections, nil
}

// prepareImport reads the backup and builds a static preview plan without
// writing to storage or syncing remote repositories.
func (s *GormService) prepareImport(ctx context.Context, archive []byte, password string, options ImportOptions) (*backupContent, *importPlan, error) {
	content, sections, err := s.openImport(archive, password, options)
	if err != nil {
		return nil, nil, err
	}
	planner := &importPlanner{service: s, content: content, restore: options.Mode == ImportRestore, chosen: sections, plan: &importPlan{sections: sections, warnings: []ImportWarning{}}}
	if err := planner.build(ctx); err != nil {
		s.log().Error("Backup import plan fails", "error", err)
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

// importStep is one change of an import. run is nil when nothing changes or
// when an earlier step makes the change. count is the number of items the
// step covers.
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
	// chosen are the sections the operator picked. The other planned
	// sections are required by them and bring only what they need.
	chosen []Section

	servedTypes   []string
	poolIDs       []string
	providerIDs   []string
	credentialIDs []string
	// credentialMap maps a backup credential ID to the stored one it lands on.
	credentialMap map[string]string
	// removedTypes are the provider types whose stored providers a plugin
	// step deletes: the types of a removed plugin and the types an updated
	// plugin drops. goneProviders and goneCredentials are the stored rows
	// those deletes take.
	removedTypes    []string
	goneProviders   []*models.ProviderInstance
	goneCredentials []string
}

func (planner *importPlanner) dependencies() Dependencies {
	return planner.service.dependencies
}

func (planner *importPlanner) includes(section Section) bool {
	return slices.Contains(planner.plan.sections, section)
}

// partial reports a section the import brings only for what the chosen
// sections need from it. Such a section adds missing items and changes and
// removes nothing.
func (planner *importPlanner) partial(section Section) bool {
	return !slices.Contains(planner.chosen, section)
}

// removes reports whether the import removes the stored items of a section
// that the backup lacks.
func (planner *importPlanner) removes(section Section) bool {
	return planner.restore && !planner.partial(section)
}

// gone reports a stored provider that a plugin step deletes.
func (planner *importPlanner) gone(providerID string) bool {
	return slices.ContainsFunc(planner.goneProviders, func(instance *models.ProviderInstance) bool { return instance.ID == providerID })
}

func newStep(section Section, kind ItemKind, action stepAction, item string, run func(ctx context.Context) error) importStep {
	if action == actionUnchanged {
		run = nil
	}
	return importStep{section: section, kind: kind, action: action, item: item, count: 1, run: run}
}

func (planner *importPlanner) step(section Section, kind ItemKind, action stepAction, item string, run func(ctx context.Context) error) {
	planner.plan.steps = append(planner.plan.steps, newStep(section, kind, action, item, run))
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
		{SectionPlugins, planner.planPlugins, planner.keepPlugins},
		{SectionProxy, planner.planProxy, planner.keepProxy},
		{SectionProviders, planner.planProviders, planner.keepProviders},
		{SectionVirtualModels, planner.planVirtualModels, nil},
		{SectionTokens, planner.planTokens, nil},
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
// Settings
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
	if settings.DirectIPv6 == nil {
		settings.DirectIPv6 = current.DirectIPv6
	}
	if settings.TimeZone == nil {
		settings.TimeZone = current.TimeZone
	}
	if settings.WeekStart == nil {
		settings.WeekStart = current.WeekStart
	}
	if settings.LogLevel == nil {
		settings.LogLevel = current.LogLevel
	}
	if settings.MaxUploadBytes == nil {
		settings.MaxUploadBytes = current.MaxUploadBytes
	}
	if settings.FetchRemoteURLs == nil {
		settings.FetchRemoteURLs = current.FetchRemoteURLs
	}
	if settings.PluginsAutoUpdate == nil {
		settings.PluginsAutoUpdate = current.PluginsAutoUpdate
	}
	planner.step(SectionSettings, KindSettings, changeAction(true, sameJSON(current, settings)), "settings", func(ctx context.Context) error {
		return planner.dependencies().Settings.PutSettings(ctx, settings)
	})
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
		planner.servedTypes = append(planner.servedTypes, plugin.TypeKeys()...)
	}
	return nil
}

type pluginPlanContext struct {
	partial          bool
	removes          bool
	repositories     []*pluginrepo.RepoRecord
	stored           []*luaplugin.PluginRecord
	repoIDMap        map[string]string
	repoLabels       map[string]string
	legacyIndexToGit map[string]bool
}

func samePluginIdentity(storedID, entryID string) bool {
	if storedID == entryID {
		return true
	}
	normalized := luaplugin.NormalizeLegacyID(entryID)
	return normalized != "" && normalized == storedID
}

func repoDisplayLabel(repository *pluginrepo.RepoRecord) string {
	if repository == nil {
		return ""
	}
	if repository.Title != "" {
		return repository.Title
	}
	if repository.SourceURL != "" {
		return repository.SourceURL
	}
	if repository.IndexURL != "" {
		return repository.IndexURL
	}
	return repository.ID
}

func (planner *importPlanner) preparePluginContext(ctx context.Context) (*pluginPlanContext, error) {
	repositories, err := planner.dependencies().Repositories.List()
	if err != nil {
		return nil, err
	}
	stored, err := planner.dependencies().Plugins.ListSQLite(ctx)
	if err != nil {
		return nil, err
	}
	repoIDMap := make(map[string]string, len(planner.content.repositories))
	repoLabels := make(map[string]string, len(planner.content.repositories))
	legacyIndexToGit := map[string]bool{}
	for _, repository := range planner.content.repositories {
		if repository == nil || repository.ID == "" {
			continue
		}
		targetID := pluginrepo.CanonicalID(repository)
		targetKind := repository.Kind
		if strings.HasPrefix(targetID, "git/") {
			targetKind = pluginrepo.RepoKindGit
		}
		label := repoDisplayLabel(repository)
		if existingIndex := slices.IndexFunc(repositories, func(current *pluginrepo.RepoRecord) bool {
			return pluginrepo.SameIdentity(current, repository)
		}); existingIndex >= 0 {
			targetID = repositories[existingIndex].ID
			targetKind = repositories[existingIndex].Kind
			if existingLabel := repoDisplayLabel(repositories[existingIndex]); existingLabel != "" {
				label = existingLabel
			}
		}
		repoIDMap[repository.ID] = targetID
		repoLabels[repository.ID] = label
		repoLabels[targetID] = label
		if repository.Kind == pluginrepo.RepoKindIndex && targetKind == pluginrepo.RepoKindGit {
			legacyIndexToGit[repository.ID] = true
		}
	}
	return &pluginPlanContext{
		partial:          planner.partial(SectionPlugins),
		removes:          planner.removes(SectionPlugins),
		repositories:     repositories,
		stored:           stored,
		repoIDMap:        repoIDMap,
		repoLabels:       repoLabels,
		legacyIndexToGit: legacyIndexToGit,
	}, nil
}

func (pluginContext *pluginPlanContext) remapOrigin(origin luaplugin.PluginOrigin) luaplugin.PluginOrigin {
	if origin.Manual || origin.RepoID == "" {
		return origin
	}
	if mapped, ok := pluginContext.repoIDMap[origin.RepoID]; ok && mapped != "" {
		origin.RepoID = mapped
	}
	return origin
}

func (pluginContext *pluginPlanContext) isLegacyOrIncompatibleStoreEntry(entry pluginEntry, originalRepoID string) bool {
	if entry.PluginAPI != "" {
		return luaplugin.CheckAPI(entry.PluginAPI) != nil
	}
	if !luaplugin.ValidID(entry.ID) {
		return true
	}
	if normalized := luaplugin.NormalizeLegacyID(entry.ID); normalized != "" && normalized != entry.ID {
		return true
	}
	return pluginContext.legacyIndexToGit[originalRepoID] && entry.Origin.Commit == ""
}

func (pluginContext *pluginPlanContext) matchStored(entry pluginEntry) int {
	if index := slices.IndexFunc(pluginContext.stored, func(current *luaplugin.PluginRecord) bool { return current.ID == entry.ID }); index >= 0 {
		return index
	}
	return slices.IndexFunc(pluginContext.stored, func(current *luaplugin.PluginRecord) bool {
		return samePluginIdentity(current.ID, entry.ID)
	})
}

func (planner *importPlanner) pluginNeeded(pluginContext *pluginPlanContext, plugin backupPlugin) bool {
	return !pluginContext.partial || slices.ContainsFunc(planner.content.providers, func(entry backupProvider) bool {
		return slices.Contains(plugin.entry.TypeKeys, entry.instance.TypeKey)
	})
}

// takenBy names the stored plugin that stays and already serves a type of
// the backup plugin: a type has one plugin.
func (planner *importPlanner) takenBy(pluginContext *pluginPlanContext, plugin backupPlugin) string {
	for _, current := range pluginContext.stored {
		staying := !pluginContext.removes || slices.ContainsFunc(planner.content.plugins, func(entry backupPlugin) bool {
			return samePluginIdentity(current.ID, entry.entry.ID)
		})
		if !samePluginIdentity(current.ID, plugin.entry.ID) && staying && slices.ContainsFunc(plugin.entry.TypeKeys, func(typeKey string) bool { return slices.Contains(current.TypeKeys(), typeKey) }) {
			return current.ID
		}
	}
	return ""
}

// planPlugins builds a static preview plan for repositories and plugins.
// Steps run in this order: repositories a plugin installs from, plugin
// removals, plugin installs, repository removals.
func (planner *importPlanner) planPlugins(ctx context.Context) error {
	pluginContext, err := planner.preparePluginContext(ctx)
	if err != nil {
		return err
	}
	var installs, removals []importStep
	handled := []string{}
	storeRepositories := []string{}
	for _, plugin := range planner.content.plugins {
		if !planner.pluginNeeded(pluginContext, plugin) {
			continue
		}
		originalRepoID := plugin.entry.Origin.RepoID
		plugin.entry.Origin = pluginContext.remapOrigin(plugin.entry.Origin)
		index := pluginContext.matchStored(plugin.entry)
		if index >= 0 {
			current := pluginContext.stored[index]
			handled = append(handled, current.ID)
			if plugin.source != nil && !pluginSourceCompatible(plugin.source) {
				planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
				planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
				continue
			}
			// A partial section keeps an installed plugin as it is. A store
			// plugin updates from the store page, never from a backup.
			if pluginContext.partial || plugin.source == nil {
				planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
				action := actionUnchanged
				if !pluginContext.partial {
					action = changeAction(true, current.Disabled == plugin.entry.Disabled)
				}
				installs = append(installs, newStep(SectionPlugins, KindPlugins, action, current.ID, planner.installPlugin(plugin, current.ID, false)))
				continue
			}
			sameSource := bytes.Equal(current.Source, plugin.source)
			if !sameSource && !pluginContext.removes {
				if order, err := luaplugin.CompareVersions(plugin.entry.Version, current.Version); err == nil && order < 0 {
					planner.warn(SectionPlugins, WarningOlderPlugin, plugin.entry.ID, current.Version)
					planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
					installs = append(installs, newStep(SectionPlugins, KindPlugins, actionUnchanged, current.ID, nil))
					continue
				}
			}
			planner.servedTypes = append(planner.servedTypes, plugin.entry.TypeKeys...)
			if !sameSource {
				// Installing a source that drops a type deletes its providers.
				for _, typeKey := range current.TypeKeys() {
					if !slices.Contains(plugin.entry.TypeKeys, typeKey) {
						planner.removedTypes = append(planner.removedTypes, typeKey)
					}
				}
			}
			action := changeAction(true, sameSource && current.Disabled == plugin.entry.Disabled)
			installs = append(installs, newStep(SectionPlugins, KindPlugins, action, current.ID, planner.installPlugin(plugin, current.ID, !sameSource)))
			continue
		}
		if plugin.source != nil && !pluginSourceCompatible(plugin.source) {
			planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
			continue
		}
		if plugin.source == nil && pluginContext.isLegacyOrIncompatibleStoreEntry(plugin.entry, originalRepoID) {
			planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
			continue
		}
		if owner := planner.takenBy(pluginContext, plugin); owner != "" {
			planner.warn(SectionPlugins, WarningPluginTypeTaken, plugin.entry.ID, owner)
			continue
		}
		planner.servedTypes = append(planner.servedTypes, plugin.entry.TypeKeys...)
		if plugin.source == nil {
			storeRepositories = append(storeRepositories, originalRepoID, plugin.entry.Origin.RepoID)
		}
		installs = append(installs, newStep(SectionPlugins, KindPlugins, actionCreate, plugin.entry.ID, planner.installPlugin(plugin, plugin.entry.ID, true)))
	}
	for _, current := range pluginContext.stored {
		switch {
		case slices.Contains(handled, current.ID):
		case pluginContext.removes:
			// Removing a plugin deletes the providers of its types.
			planner.removedTypes = append(planner.removedTypes, current.TypeKeys()...)
			removals = append(removals, newStep(SectionPlugins, KindPlugins, actionRemove, current.ID, func(ctx context.Context) error {
				return planner.dependencies().Plugins.DeleteSQLite(ctx, current.ID)
			}))
		default:
			planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
		}
	}
	for _, repository := range planner.content.repositories {
		if pluginContext.partial && !slices.Contains(storeRepositories, repository.ID) && !slices.Contains(storeRepositories, pluginContext.repoIDMap[repository.ID]) {
			continue
		}
		exists := slices.ContainsFunc(pluginContext.repositories, func(current *pluginrepo.RepoRecord) bool {
			return pluginrepo.SameIdentity(current, repository)
		})
		planner.step(SectionPlugins, KindRepositories, changeAction(exists, true), repoDisplayLabel(repository), func(context.Context) error {
			return planner.dependencies().Repositories.Restore(repository)
		})
	}
	planner.plan.steps = append(planner.plan.steps, removals...)
	planner.plan.steps = append(planner.plan.steps, installs...)
	if pluginContext.removes {
		for _, current := range pluginContext.repositories {
			if current.Builtin || slices.ContainsFunc(planner.content.repositories, func(repository *pluginrepo.RepoRecord) bool {
				return pluginrepo.SameIdentity(current, repository)
			}) {
				continue
			}
			planner.step(SectionPlugins, KindRepositories, actionRemove, repoDisplayLabel(current), func(context.Context) error {
				return planner.dependencies().Repositories.Remove(current.ID)
			})
		}
	}
	return nil
}

// applyPlugins executes repository restores, plugin removals, plugin installs
// (falling back to the latest compatible store version for legacy or missing
// commits), and repository removals. Only actually installed plugins populate
// servedTypes for later phases.
func (planner *importPlanner) applyPlugins(ctx context.Context, result *ImportResult, done *int) error {
	pluginContext, err := planner.preparePluginContext(ctx)
	if err != nil {
		return err
	}
	recordStep := func(section Section, kind ItemKind, action stepAction, item string, run func(ctx context.Context) error) bool {
		step := newStep(section, kind, action, item, run)
		planner.plan.steps = append(planner.plan.steps, step)
		if step.run != nil {
			if err := step.run(ctx); err != nil {
				planner.service.log().Error("Backup import stopped", "subsystem", string(step.section), "detail", step.item, "error", err)
				result.Failure = &ImportFailure{Section: step.section, Kind: step.kind, Item: step.item, Error: err.Error()}
				return false
			}
		}
		*done++
		return true
	}

	storeRepositories := []string{}
	handled := []string{}
	for _, plugin := range planner.content.plugins {
		if !planner.pluginNeeded(pluginContext, plugin) {
			continue
		}
		originalRepoID := plugin.entry.Origin.RepoID
		remappedOrigin := pluginContext.remapOrigin(plugin.entry.Origin)
		if index := pluginContext.matchStored(plugin.entry); index >= 0 {
			handled = append(handled, pluginContext.stored[index].ID)
			continue
		}
		if plugin.source == nil {
			storeRepositories = append(storeRepositories, originalRepoID, remappedOrigin.RepoID)
		}
	}

	// Restore repositories before resolving store plugins so newly added
	// stores can be synced and queried.
	for _, repository := range planner.content.repositories {
		if pluginContext.partial && !slices.Contains(storeRepositories, repository.ID) && !slices.Contains(storeRepositories, pluginContext.repoIDMap[repository.ID]) {
			continue
		}
		exists := slices.ContainsFunc(pluginContext.repositories, func(current *pluginrepo.RepoRecord) bool {
			return pluginrepo.SameIdentity(current, repository)
		})
		if !recordStep(SectionPlugins, KindRepositories, changeAction(exists, true), repoDisplayLabel(repository), func(context.Context) error {
			return planner.dependencies().Repositories.Restore(repository)
		}) {
			return nil
		}
	}

	// Remove plugins before installing new ones so replacements can claim
	// their provider type keys.
	for _, current := range pluginContext.stored {
		switch {
		case slices.Contains(handled, current.ID):
		case pluginContext.removes:
			planner.removedTypes = append(planner.removedTypes, current.TypeKeys()...)
			if !recordStep(SectionPlugins, KindPlugins, actionRemove, current.ID, func(ctx context.Context) error {
				return planner.dependencies().Plugins.DeleteSQLite(ctx, current.ID)
			}) {
				return nil
			}
		default:
			planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
		}
	}

	for _, plugin := range planner.content.plugins {
		if !planner.pluginNeeded(pluginContext, plugin) {
			continue
		}
		originalRepoID := plugin.entry.Origin.RepoID
		plugin.entry.Origin = pluginContext.remapOrigin(plugin.entry.Origin)
		index := pluginContext.matchStored(plugin.entry)
		if index >= 0 {
			current := pluginContext.stored[index]
			if plugin.source != nil && !pluginSourceCompatible(plugin.source) {
				planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
				planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
				continue
			}
			if pluginContext.partial || plugin.source == nil {
				planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
				action := actionUnchanged
				if !pluginContext.partial {
					action = changeAction(true, current.Disabled == plugin.entry.Disabled)
				}
				if !recordStep(SectionPlugins, KindPlugins, action, current.ID, planner.installPlugin(plugin, current.ID, false)) {
					return nil
				}
				continue
			}
			sameSource := bytes.Equal(current.Source, plugin.source)
			if !sameSource && !pluginContext.removes {
				if order, err := luaplugin.CompareVersions(plugin.entry.Version, current.Version); err == nil && order < 0 {
					planner.warn(SectionPlugins, WarningOlderPlugin, plugin.entry.ID, current.Version)
					planner.servedTypes = append(planner.servedTypes, current.TypeKeys()...)
					recordStep(SectionPlugins, KindPlugins, actionUnchanged, current.ID, nil)
					continue
				}
			}
			if !sameSource {
				for _, typeKey := range current.TypeKeys() {
					if !slices.Contains(plugin.entry.TypeKeys, typeKey) {
						planner.removedTypes = append(planner.removedTypes, typeKey)
					}
				}
			}
			action := changeAction(true, sameSource && current.Disabled == plugin.entry.Disabled)
			if !recordStep(SectionPlugins, KindPlugins, action, current.ID, planner.installPlugin(plugin, current.ID, !sameSource)) {
				return nil
			}
			planner.servedTypes = append(planner.servedTypes, plugin.entry.TypeKeys...)
			continue
		}
		if plugin.source != nil {
			if !pluginSourceCompatible(plugin.source) {
				planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
				continue
			}
			if owner := planner.takenBy(pluginContext, plugin); owner != "" {
				planner.warn(SectionPlugins, WarningPluginTypeTaken, plugin.entry.ID, owner)
				continue
			}
			installed, err := planner.dependencies().Plugins.Install(ctx, luaplugin.InstallRequest{Source: plugin.source, Origin: plugin.entry.Origin})
			if err != nil {
				if errors.Is(err, luaplugin.ErrTypeKeyConflict) {
					planner.warn(SectionPlugins, WarningPluginTypeTaken, plugin.entry.ID, err.Error())
					continue
				}
				result.Failure = &ImportFailure{Section: SectionPlugins, Kind: KindPlugins, Item: plugin.entry.ID, Error: err.Error()}
				planner.plan.steps = append(planner.plan.steps, newStep(SectionPlugins, KindPlugins, actionCreate, plugin.entry.ID, nil))
				return nil
			}
			if installed.Disabled != plugin.entry.Disabled {
				if _, err := planner.dependencies().Plugins.SetDisabled(ctx, installed.ID, plugin.entry.Disabled); err != nil {
					result.Failure = &ImportFailure{Section: SectionPlugins, Kind: KindPlugins, Item: installed.ID, Error: err.Error()}
					planner.plan.steps = append(planner.plan.steps, newStep(SectionPlugins, KindPlugins, actionCreate, installed.ID, nil))
					return nil
				}
			}
			planner.servedTypes = append(planner.servedTypes, installed.TypeKeys()...)
			recordStep(SectionPlugins, KindPlugins, actionCreate, installed.ID, nil)
			continue
		}
		if owner := planner.takenBy(pluginContext, plugin); owner != "" {
			planner.warn(SectionPlugins, WarningPluginTypeTaken, plugin.entry.ID, owner)
			continue
		}
		installed, ok := planner.resolveAndInstallStorePlugin(ctx, plugin, originalRepoID, pluginContext)
		if !ok {
			continue
		}
		if installed.Disabled != plugin.entry.Disabled {
			if _, err := planner.dependencies().Plugins.SetDisabled(ctx, installed.ID, plugin.entry.Disabled); err != nil {
				result.Failure = &ImportFailure{Section: SectionPlugins, Kind: KindPlugins, Item: installed.ID, Error: err.Error()}
				planner.plan.steps = append(planner.plan.steps, newStep(SectionPlugins, KindPlugins, actionCreate, installed.ID, nil))
				return nil
			}
		}
		planner.servedTypes = append(planner.servedTypes, installed.TypeKeys()...)
		recordStep(SectionPlugins, KindPlugins, actionCreate, installed.ID, nil)
	}

	if pluginContext.removes {
		for _, current := range pluginContext.repositories {
			if current.Builtin || slices.ContainsFunc(planner.content.repositories, func(repository *pluginrepo.RepoRecord) bool {
				return pluginrepo.SameIdentity(current, repository)
			}) {
				continue
			}
			if !recordStep(SectionPlugins, KindRepositories, actionRemove, repoDisplayLabel(current), func(context.Context) error {
				return planner.dependencies().Repositories.Remove(current.ID)
			}) {
				return nil
			}
		}
	}
	return nil
}

// resolveAndInstallStorePlugin tries the exact backup reference first when it
// is a compatible API 3 entry, then falls back to the latest compatible version
// in the repository (searching by normalized plugin ID if the path moved). Any
// missing, incompatible, or unreachable store plugin logs a warning and is
// skipped so the rest of the backup imports.
func (planner *importPlanner) resolveAndInstallStorePlugin(
	ctx context.Context,
	plugin backupPlugin,
	originalRepoID string,
	pluginContext *pluginPlanContext,
) (*luaplugin.PluginRecord, bool) {
	origin := plugin.entry.Origin
	repoTarget := pluginContext.repoLabels[origin.RepoID]
	if repoTarget == "" {
		repoTarget = pluginContext.repoLabels[originalRepoID]
	}
	if repoTarget == "" {
		repoTarget = origin.RepoID
	}
	tryInstall := func(source []byte, targetOrigin luaplugin.PluginOrigin, requireExactID bool) (*luaplugin.PluginRecord, bool, bool) {
		manifest, err := luaplugin.ParseManifest(source)
		if err != nil || luaplugin.CheckAPI(manifest.API) != nil {
			return nil, false, false
		}
		if requireExactID {
			if manifest.ID != plugin.entry.ID {
				return nil, false, false
			}
		} else if !samePluginIdentity(manifest.ID, plugin.entry.ID) {
			return nil, false, false
		}
		installed, err := planner.dependencies().Plugins.Install(ctx, luaplugin.InstallRequest{Source: source, Origin: targetOrigin})
		if err != nil {
			if errors.Is(err, luaplugin.ErrTypeKeyConflict) {
				planner.warn(SectionPlugins, WarningPluginTypeTaken, plugin.entry.ID, err.Error())
				return nil, true, false
			}
			var compatError *luaplugin.APICompatError
			if errors.As(err, &compatError) {
				planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
				return nil, true, false
			}
			return nil, false, false
		}
		return installed, true, true
	}

	if !pluginContext.isLegacyOrIncompatibleStoreEntry(plugin.entry, originalRepoID) {
		var source []byte
		var err error
		if origin.Commit != "" {
			source, err = planner.dependencies().Repositories.FetchFileAtCommit(ctx, origin.RepoID, origin.Path, origin.Commit)
		} else {
			source, err = planner.dependencies().Repositories.FetchFile(ctx, origin.RepoID, origin.Path)
		}
		if err == nil {
			if installed, handled, ok := tryInstall(source, origin, true); handled {
				return installed, ok
			}
		}
	}

	resolve := planner.dependencies().Plugins.ResolvePermissions
	candidate, err := planner.dependencies().Repositories.LatestCompatible(ctx, origin.RepoID, origin.Path, resolve)
	if err != nil {
		planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
		return nil, false
	}
	if candidate.PluginID == "" || !samePluginIdentity(candidate.PluginID, plugin.entry.ID) {
		files, listErr := planner.dependencies().Repositories.ListPluginFiles(ctx, origin.RepoID)
		if listErr != nil {
			planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
			return nil, false
		}
		found := false
		for _, file := range files {
			if file.Path == origin.Path {
				continue
			}
			alt, altErr := planner.dependencies().Repositories.LatestCompatible(ctx, origin.RepoID, file.Path, resolve)
			if altErr != nil || alt.PluginID == "" || !samePluginIdentity(alt.PluginID, plugin.entry.ID) {
				continue
			}
			candidate = alt
			found = true
			break
		}
		if !found {
			planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
			return nil, false
		}
	}
	if candidate.Compatibility != nil && !candidate.Compatibility.Compatible {
		planner.warn(SectionPlugins, WarningIncompatiblePlugin, plugin.entry.ID, luaplugin.PluginAPIVersion.String())
		return nil, false
	}
	if candidate.Error != "" {
		planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
		return nil, false
	}
	source, err := planner.dependencies().Repositories.FetchFileAtCommit(ctx, origin.RepoID, candidate.Path, candidate.CommitHash)
	if err != nil {
		planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
		return nil, false
	}
	targetOrigin := luaplugin.PluginOrigin{RepoID: origin.RepoID, Path: candidate.Path, Commit: candidate.CommitHash}
	if installed, handled, ok := tryInstall(source, targetOrigin, false); handled {
		return installed, ok
	}
	planner.warn(SectionPlugins, WarningStorePluginUnavailable, plugin.entry.ID, repoTarget)
	return nil, false
}

// installPlugin installs the plugin when install is set, then sets the
// backup's disabled state on targetID.
func (planner *importPlanner) installPlugin(plugin backupPlugin, targetID string, install bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if install {
			source, err := planner.pluginSource(ctx, plugin)
			if err != nil {
				return err
			}
			installed, err := planner.dependencies().Plugins.Install(ctx, luaplugin.InstallRequest{Source: source, Origin: plugin.entry.Origin})
			if err != nil {
				return err
			}
			if installed.Disabled == plugin.entry.Disabled {
				return nil
			}
			targetID = installed.ID
		}
		_, err := planner.dependencies().Plugins.SetDisabled(ctx, targetID, plugin.entry.Disabled)
		return err
	}
}

// pluginSource returns the backup source of a plugin, or downloads a store
// plugin from its repository.
func (planner *importPlanner) pluginSource(ctx context.Context, plugin backupPlugin) ([]byte, error) {
	if plugin.source != nil {
		return plugin.source, nil
	}
	origin := plugin.entry.Origin
	var source []byte
	var err error
	if origin.Commit != "" {
		source, err = planner.dependencies().Repositories.FetchFileAtCommit(ctx, origin.RepoID, origin.Path, origin.Commit)
	} else {
		source, err = planner.dependencies().Repositories.FetchFile(ctx, origin.RepoID, origin.Path)
	}
	if err != nil {
		return nil, fmt.Errorf("download plugin %q from its store: %w", plugin.entry.ID, err)
	}
	manifest, err := luaplugin.ParseManifest(source)
	if err != nil {
		return nil, fmt.Errorf("plugin %q in the store: manifest: %w", plugin.entry.ID, err)
	}
	if !samePluginIdentity(manifest.ID, plugin.entry.ID) {
		return nil, fmt.Errorf("the store file %s holds plugin %q, not %q: %w", origin.Path, manifest.ID, plugin.entry.ID, apierrors.ErrInvalidInput)
	}
	return source, nil
}

func pluginSourceCompatible(source []byte) bool {
	manifest, err := luaplugin.ParseManifest(source)
	if err != nil {
		return false
	}
	return luaplugin.CheckAPI(manifest.API) == nil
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
	partial := planner.partial(SectionProxy)
	// needed reports a pool the import restores: every pool of a chosen
	// section, else one a backup provider routes through.
	needed := func(poolID string) bool {
		return !partial || slices.ContainsFunc(planner.content.providers, func(entry backupProvider) bool {
			reference, err := models.ParseProxyPoolRef(entry.instance.Config)
			return err == nil && reference.Pool == poolID
		})
	}
	planner.poolIDs = []string{proxypool.BuiltinFreePoolID}
	if backup.Settings != nil && !partial {
		settings := *backup.Settings
		planner.step(SectionProxy, KindProxySettings, changeAction(true, sameJSON(current.Settings, &settings)), "proxy", func(ctx context.Context) error {
			return planner.dependencies().Proxy.ImportPools(ctx, &models.ProxyPoolsBundle{Version: models.ProxyDataVersion, Settings: &settings, Pools: []models.CustomProxyPool{}})
		})
	}
	handled := []string{}
	for _, pool := range backup.Pools {
		if !needed(pool.ID) {
			continue
		}
		planner.poolIDs = append(planner.poolIDs, pool.ID)
		index := slices.IndexFunc(current.Pools, func(stored models.CustomProxyPool) bool { return stored.ID == pool.ID })
		if index >= 0 {
			handled = append(handled, pool.ID)
		}
		same := index >= 0 && (partial || current.Pools[index].Name == pool.Name && slices.Equal(current.Pools[index].Entries, pool.Entries))
		planner.step(SectionProxy, KindProxyPools, changeAction(index >= 0, same), pool.Name, func(ctx context.Context) error {
			return planner.dependencies().Proxy.ImportPools(ctx, &models.ProxyPoolsBundle{Version: models.ProxyDataVersion, Pools: []models.CustomProxyPool{pool}})
		})
	}
	for _, stored := range current.Pools {
		if slices.Contains(handled, stored.ID) {
			continue
		}
		inBackup := slices.ContainsFunc(backup.Pools, func(pool models.CustomProxyPool) bool { return pool.ID == stored.ID })
		if inBackup || !planner.removes(SectionProxy) {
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

// storedProviders lists the stored providers and credentials that are still
// in place when the providers section runs. The ones a plugin step deletes
// go to goneProviders and goneCredentials.
func (planner *importPlanner) storedProviders(ctx context.Context) ([]*models.ProviderInstance, []*models.Credential, error) {
	providers, err := planner.dependencies().Providers.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	credentials, err := planner.dependencies().Credentials.ListAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	kept := []*models.ProviderInstance{}
	for _, instance := range providers {
		if slices.Contains(planner.removedTypes, instance.TypeKey) {
			planner.goneProviders = append(planner.goneProviders, instance)
			continue
		}
		kept = append(kept, instance)
	}
	keptCredentials := []*models.Credential{}
	for _, credential := range credentials {
		if planner.gone(credential.ProviderID) {
			planner.goneCredentials = append(planner.goneCredentials, credential.ID)
			continue
		}
		keptCredentials = append(keptCredentials, credential)
	}
	return kept, keptCredentials, nil
}

// keepProviders records the stored providers and credentials when the
// providers section is not imported.
func (planner *importPlanner) keepProviders(ctx context.Context) error {
	if !planner.includes(SectionVirtualModels) && !planner.includes(SectionTokens) {
		return nil
	}
	providers, credentials, err := planner.storedProviders(ctx)
	if err != nil {
		return err
	}
	for _, instance := range providers {
		planner.providerIDs = append(planner.providerIDs, instance.ID)
	}
	for _, credential := range credentials {
		planner.credentialIDs = append(planner.credentialIDs, credential.ID)
	}
	return nil
}

func (planner *importPlanner) planProviders(ctx context.Context) error {
	providers, credentials, err := planner.storedProviders(ctx)
	if err != nil {
		return err
	}
	inBackup := func(providerID string) bool {
		return slices.ContainsFunc(planner.content.providers, func(entry backupProvider) bool { return entry.instance.ID == providerID })
	}
	planner.providerIDs = []string{}
	for _, stored := range providers {
		if provider.RouterManaged(stored.TypeKey) {
			planner.providerIDs = append(planner.providerIDs, stored.ID)
		}
	}
	for _, entry := range planner.content.providers {
		instance := *entry.instance
		// A network-backed row only anchors the rules that name it. A row of
		// the same id on this router serves that purpose already.
		if instance.TypeKey == provider.TypeNetwork {
			if slices.ContainsFunc(providers, func(stored *models.ProviderInstance) bool { return stored.ID == instance.ID }) {
				if !slices.Contains(planner.providerIDs, instance.ID) {
					planner.providerIDs = append(planner.providerIDs, instance.ID)
				}
				continue
			}
		} else if instance.TypeKey != provider.TypeCustom && !slices.Contains(planner.servedTypes, instance.TypeKey) {
			planner.warn(SectionProviders, WarningMissingPlugin, instance.Name, instance.TypeKey)
			if planner.content.hasSecrets() && len(entry.credentials) > 0 {
				if err := planner.planCredentials(entry.credentials, instance.ID, credentials); err != nil {
					return err
				}
			}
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
	for _, stored := range planner.goneProviders {
		if !inBackup(stored.ID) {
			// The plugin step that removes its type deletes it.
			planner.plan.steps = append(planner.plan.steps, newStep(SectionProviders, KindProviders, actionRemove, stored.Name, nil))
		}
	}
	for _, stored := range providers {
		if provider.RouterManaged(stored.TypeKey) || inBackup(stored.ID) {
			continue
		}
		if planner.removes(SectionProviders) {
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
	if planner.removes(SectionProviders) {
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
		if !planner.removes(SectionProviders) {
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

// planVirtualModels plans the manual virtual models. A stored model is
// compared without the members of providers a plugin step deletes: those
// member rows go with their provider.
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
		same := false
		if index >= 0 {
			current := stored[index]
			members := slices.DeleteFunc(slices.Clone(current.Models), func(member models.VirtualModelEntry) bool {
				providerID, _, err := member.ModelID.Parse()
				return err == nil && planner.gone(providerID)
			})
			same = current.Name == restored.Name && current.Description == restored.Description &&
				current.Instruction == restored.Instruction && current.Disabled == restored.Disabled && slices.Equal(members, restored.Models)
		}
		planner.step(SectionVirtualModels, KindVirtualModels, changeAction(index >= 0, same), restored.Name, func(ctx context.Context) error {
			return planner.dependencies().Virtual.Restore(ctx, &restored)
		})
	}
	if planner.removes(SectionVirtualModels) {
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
			sameJSON(normalizedRules(planner.withoutGone(stored[index].Rules)), normalizedRules(restored.Rules))
		planner.step(SectionTokens, KindTokens, changeAction(index >= 0, same), restored.Name, func(ctx context.Context) error {
			return planner.dependencies().Tokens.Restore(ctx, &restored)
		})
	}
	if planner.removes(SectionTokens) {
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

// withoutGone drops from stored token rules the providers and credentials a
// plugin step deletes: their rule rows go with them.
func (planner *importPlanner) withoutGone(rules models.AccessRules) models.AccessRules {
	goneCredential := func(credentialID string) bool { return slices.Contains(planner.goneCredentials, credentialID) }
	kept := rules
	kept.AllowedProviders = slices.DeleteFunc(slices.Clone(rules.AllowedProviders), planner.gone)
	kept.AllowedModels = slices.DeleteFunc(slices.Clone(rules.AllowedModels), func(modelID models.ModelId) bool {
		providerID, _, err := modelID.Parse()
		return err == nil && planner.gone(providerID)
	})
	kept.AllowedCredentials = slices.DeleteFunc(slices.Clone(rules.AllowedCredentials), goneCredential)
	kept.CredentialScopes = []models.CredentialScope{}
	for _, scope := range rules.CredentialScopes {
		if planner.gone(scope.ProviderID) {
			continue
		}
		kept.CredentialScopes = append(kept.CredentialScopes, models.CredentialScope{
			ProviderID:    scope.ProviderID,
			All:           scope.All,
			CredentialIDs: slices.DeleteFunc(slices.Clone(scope.CredentialIDs), goneCredential),
		})
	}
	return kept
}

// tokenRules maps backup credential IDs to the stored ones and drops the
// providers and credentials that will be missing.
func (planner *importPlanner) tokenRules(tokenName string, rules models.AccessRules) models.AccessRules {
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
func normalizedRules(rules models.AccessRules) models.AccessRules {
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
