package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/statepool"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Install and migration bounds.
const (
	eventsRetentionDays  = 3
	migrationObjectLimit = pluginspec.MigrationObjectTimeout
	migrationStepLimit   = pluginspec.MigrationStepTimeout
	poolSweepInterval    = 30 * time.Second
)

// ErrDowngrade refuses a version older than the installed one.
var ErrDowngrade = errors.New("the plugin version is older than the installed one: old code may misread migrated data")

// LibraryResolver finds a library version that satisfies a range, from the
// repository the plugin came from or the router's library cache.
type LibraryResolver func(ctx context.Context, origin PluginOrigin, id string, versionRange VersionRange) (Library, error)

// SetLibraryResolver wires library resolution for installs.
func (s *Service) SetLibraryResolver(resolver LibraryResolver) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.libraryResolver = resolver
}

// New builds the plugin service and loads the registry.
func New(database *db.Database, logger *slog.Logger) (*Service, error) {
	if database == nil || database.Handle == nil || database.Cache == nil || database.Events == nil {
		return nil, fmt.Errorf("luaplugin sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	eventsService, err := events.New(database, eventsRetentionDays)
	if err != nil {
		return nil, err
	}
	service := newService(logger)
	service.database = database.Handle
	service.cache = database.Cache
	service.eventsService = eventsService
	if err := service.rebuild(context.Background()); err != nil {
		return nil, err
	}
	if err := service.loadCatalogs(context.Background()); err != nil {
		return nil, err
	}
	service.startPoolSweeper()
	return service, nil
}

// newService builds a service without storage, for dry-runs and the
// command line.
func newService(logger *slog.Logger) *Service {
	service := &Service{
		logger:        logger,
		registry:      map[string]*PluginRecord{},
		disabledTypes: map[string]bool{},
		sources:       map[string]*PluginRecord{},
		programs:      map[string]*program{},
		crashes:       map[string][]CrashEntry{},
		runtimeLimits: DefaultLimits,
		clockSource:   stdlib.SystemClock(),
		limiter:       newConcurrencyLimiter(),
		locks:         newNamedLocks(),
		views:         newViewManager(),
		topics:        newTopicHub(),
		catalogs:      newCatalogIndex(),
		outboxWake:    make(chan struct{}, 1),
	}
	service.caches = newPluginCaches(func() time.Time { return service.clock().Now() })
	service.pool = statepool.New[*sandbox](service.poolOptions(DefaultLimits))
	return service
}

// NewOffline builds a service for the command line: no database, the
// given clock.
func NewOffline(logger *slog.Logger, clock stdlib.Clock) *Service {
	service := newService(logger)
	if clock != nil {
		service.clockSource = clock
	}
	return service
}

func (s *Service) startPoolSweeper() {
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		ticker := time.NewTicker(poolSweepInterval)
		defer ticker.Stop()
		ctx := s.backgroundContext()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.pool.Sweep()
			}
		}
	}()
}

// offlineService serves manifest reads that need no router.
var offlineService = newService(nil)

// ParseManifest reads the manifest of a plugin source without running the
// rest of the file.
func ParseManifest(source []byte) (*Manifest, error) {
	chunk, err := compileOnce("plugin.lua", source)
	if err != nil {
		return nil, err
	}
	sb, err := offlineService.newSandbox(&program{pluginID: "manifest", chunk: chunk, libraries: map[string]*compiledChunk{}}, loadManifest)
	if err != nil {
		return nil, err
	}
	defer sb.Close()
	if !sb.declared.manifestSeen {
		return nil, errors.New("the plugin never calls plugin.manifest")
	}
	return sb.declared.manifest, nil
}

// ReadLibraryManifest reads the manifest of a library source whose id is
// not known yet, such as a local file.
func ReadLibraryManifest(source []byte) (*Manifest, error) {
	return ParseLibraryManifest("", source)
}

// ParseLibraryManifest reads the manifest of a library source. A non-empty
// id must match the manifest id.
func ParseLibraryManifest(id string, source []byte) (*Manifest, error) {
	name := id + ".lua"
	if id == "" {
		name = "library.lua"
	}
	chunk, err := compileOnce(name, source)
	if err != nil {
		return nil, err
	}
	L := lua.NewState(lualib.StateOptions(DefaultLimits.StateMemory))
	sb := &sandbox{L: L, program: &program{pluginID: id, libraries: map[string]*compiledChunk{}}, service: offlineService, mode: loadManifest,
		modules: map[string]lua.LValue{}, loading: map[string]bool{}, declared: newDeclarations(), clock: stdlib.SystemClock(), createdAt: time.Now()}
	defer sb.Close()
	if err := sb.prepare(); err != nil {
		return nil, err
	}
	sb.declared.currentLibrary = &libraryDeclaration{id: id}
	ctx, cancel := context.WithTimeout(context.Background(), topLevelTimeout)
	defer cancel()
	L.SetContext(ctx)
	function := L.NewFunctionFromProto(chunk.proto)
	function.Env = sb.env
	L.Push(function)
	if err := L.PCall(0, 0, nil); err != nil && !errors.Is(describeLoadError(err), errManifestRead) {
		return nil, describeLoadError(err)
	}
	if !sb.declared.currentLibrary.manifestSeen {
		return nil, fmt.Errorf("library %q never calls library.manifest", id)
	}
	return sb.declared.currentLibrary.manifest, nil
}

// InstallRequest is one install or update.
type InstallRequest struct {
	Source []byte
	Origin PluginOrigin
	// Libraries are library files that came with the plugin, tried before
	// the resolver.
	Libraries []Library
	// ApprovedDigest is the digest of the permissions the operator
	// approved. Empty approves nothing: API clients install without a
	// review.
	ApprovedDigest string
	// Force installs a version older than the installed one.
	Force bool
}

// Preview is what an install would do.
type Preview struct {
	Manifest    *Manifest     `json:"manifest"`
	Permissions Permissions   `json:"permissions"`
	Libraries   []LibraryLock `json:"libraries"`
	// TypeKeys are the provider keys the source declares, sorted.
	TypeKeys  []string `json:"type_keys"`
	Widens    bool     `json:"widens"`
	Downgrade bool     `json:"downgrade"`
}

// prepared is a checked install before it touches the database.
type preparedInstall struct {
	manifest   *Manifest
	libraries  []Library
	descriptor *Descriptor
	existing   *PluginRecord
}

// resolveLibraries resolves the library ranges of a manifest and of its
// libraries, depth first.
func (s *Service) resolveLibraries(ctx context.Context, request InstallRequest, manifest *Manifest) ([]Library, error) {
	s.wiringMu.RLock()
	resolver := s.libraryResolver
	s.wiringMu.RUnlock()
	resolved := map[string]Library{}
	var order []string
	total := len(request.Source)
	var visit func(ranges map[string]string, path []string) error
	visit = func(ranges map[string]string, path []string) error {
		ids := make([]string, 0, len(ranges))
		for id := range ranges {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			for _, seen := range path {
				if seen == id {
					return fmt.Errorf("library %q requires itself through %s", id, strings.Join(path, " -> "))
				}
			}
			versionRange, err := ParseVersionRange(ranges[id])
			if err != nil {
				return fmt.Errorf("library %q: %w", id, err)
			}
			if existing, ok := resolved[id]; ok {
				version, _ := ParseSemVer(existing.Version)
				if !versionRange.Contains(version) {
					return fmt.Errorf("library %q: version %s does not satisfy %q", id, existing.Version, ranges[id])
				}
				continue
			}
			library, found, err := findBundled(request.Libraries, id, versionRange)
			if err != nil {
				return err
			}
			if !found {
				if resolver == nil {
					return fmt.Errorf("library %q %s: no repository can resolve it", id, ranges[id])
				}
				library, err = resolver(ctx, request.Origin, id, versionRange)
				if err != nil {
					return fmt.Errorf("library %q %s: %w", id, ranges[id], err)
				}
			}
			if len(library.Source) > maxLibrarySource {
				return fmt.Errorf("library %q is larger than 1 MiB", id)
			}
			total += len(library.Source)
			if total > maxBundleSource {
				return errors.New("the plugin with its libraries is larger than 4 MiB")
			}
			libraryManifest, err := ParseLibraryManifest(id, library.Source)
			if err != nil {
				return fmt.Errorf("library %q: %w", id, err)
			}
			library.Version = libraryManifest.Version
			resolved[id] = library
			if err := visit(libraryManifest.Libraries, append(path, id)); err != nil {
				return err
			}
			order = append(order, id)
		}
		return nil
	}
	if err := visit(manifest.Libraries, nil); err != nil {
		return nil, err
	}
	libraries := make([]Library, 0, len(order))
	for _, id := range order {
		libraries = append(libraries, resolved[id])
	}
	return libraries, nil
}

// ResolvePermissions turns the permissions a manifest requests, with its
// library ranges, into the ones an install from origin asks for now: with
// the versions it would lock.
func (s *Service) ResolvePermissions(ctx context.Context, origin PluginOrigin, requested Permissions) (Permissions, error) {
	if len(requested.Libraries) == 0 {
		return requested, nil
	}
	libraries, err := s.resolveLibraries(ctx, InstallRequest{Origin: origin}, &Manifest{Libraries: requested.Libraries})
	if err != nil {
		return Permissions{}, err
	}
	requested.Libraries = libraryApprovals(libraries)
	return requested.sealed(), nil
}

// LibraryUpdate is a newer version of a library an installed plugin locks.
type LibraryUpdate struct {
	ID      string `json:"id"`
	Current string `json:"current"`
	Latest  string `json:"latest"`
}

// LibraryUpdates lists the libraries of an installed plugin that have a
// newer version within its ranges. Installing the same plugin version again
// locks them.
func (s *Service) LibraryUpdates(ctx context.Context, pluginRecord *PluginRecord) ([]LibraryUpdate, error) {
	updates := []LibraryUpdate{}
	manifest := pluginRecord.Manifest()
	if len(manifest.Libraries) == 0 {
		return updates, nil
	}
	libraries, err := s.resolveLibraries(ctx, InstallRequest{Origin: pluginRecord.Origin}, manifest)
	if err != nil {
		return nil, err
	}
	locked := map[string]string{}
	for _, library := range pluginRecord.Libraries {
		locked[library.ID] = library.Version
	}
	for _, library := range libraries {
		if isDowngrade(library.Version, locked[library.ID]) {
			updates = append(updates, LibraryUpdate{ID: library.ID, Current: locked[library.ID], Latest: library.Version})
		}
	}
	return updates, nil
}

func findBundled(libraries []Library, id string, versionRange VersionRange) (Library, bool, error) {
	var best *Library
	var bestVersion SemVer
	for index := range libraries {
		library := libraries[index]
		manifest, err := ParseLibraryManifest(id, library.Source)
		if err != nil || manifest.ID != id {
			continue
		}
		version, err := ParseSemVer(manifest.Version)
		if err != nil || !versionRange.Contains(version) {
			continue
		}
		if best == nil || version.Compare(bestVersion) > 0 {
			copied := library
			copied.ID, copied.Version = id, version.String()
			best, bestVersion = &copied, version
		}
	}
	if best == nil {
		return Library{}, false, nil
	}
	return *best, true, nil
}

// prepare checks a source: manifest, libraries and the dry-run.
func (s *Service) prepare(ctx context.Context, request InstallRequest) (*preparedInstall, error) {
	if len(request.Source) == 0 {
		return nil, errors.New("the plugin source is empty")
	}
	if len(request.Source) > maxPluginSource {
		return nil, errors.New("the plugin source is larger than 1 MiB")
	}
	manifest, err := ParseManifest(request.Source)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := CheckAPI(manifest.API); err != nil {
		return nil, err
	}
	libraries, err := s.resolveLibraries(ctx, request, manifest)
	if err != nil {
		return nil, err
	}
	compiled, err := newProgram(manifest.ID, request.Source, libraries)
	if err != nil {
		s.pruneCompileCache()
		return nil, err
	}
	// Preview and install dry-runs compile a program that is not stored.
	defer s.pruneCompileCache()
	sb, err := s.newSandbox(compiled, loadDryRun)
	if err != nil {
		return nil, fmt.Errorf("dry-run: %w", err)
	}
	descriptor := sb.declared.descriptor()
	sb.Close()
	for _, library := range libraries {
		descriptor.Libraries = append(descriptor.Libraries, LibraryLock{ID: library.ID, Version: library.Version, SHA256: SourceDigest(library.Source), Source: library.Origin})
	}
	result := &preparedInstall{manifest: manifest, libraries: libraries, descriptor: descriptor}
	if s.database != nil {
		existing, err := s.GetSQLite(ctx, manifest.ID)
		switch {
		case err == nil:
			result.existing = existing
		case !errors.Is(err, apierrors.ErrNotFound):
			return nil, err
		}
	}
	return result, nil
}

// Preview checks a source and reports what installing it would ask for.
func (s *Service) Preview(ctx context.Context, request InstallRequest) (*Preview, error) {
	prepared, err := s.prepare(ctx, request)
	if err != nil {
		return nil, err
	}
	permissions := prepared.manifest.Permissions(libraryApprovals(prepared.libraries))
	typeKeys := append([]string{}, prepared.descriptor.ProviderKeys...)
	slices.Sort(typeKeys)
	preview := &Preview{Manifest: prepared.manifest, Permissions: permissions, Libraries: prepared.descriptor.Libraries, TypeKeys: typeKeys}
	if preview.Libraries == nil {
		preview.Libraries = []LibraryLock{}
	}
	if prepared.existing != nil {
		preview.Widens = permissions.Widens(prepared.existing.Permissions())
		preview.Downgrade = isDowngrade(prepared.existing.Version, prepared.manifest.Version)
	}
	return preview, nil
}

func isDowngrade(installed, next string) bool {
	old, errOld := ParseSemVer(installed)
	current, errNew := ParseSemVer(next)
	return errOld == nil && errNew == nil && current.Compare(old) < 0
}

// Description is what the store catalog shows about a plugin version.
type Description struct {
	Subsystems []string      `json:"subsystems"`
	Icon       string        `json:"icon,omitempty"`
	Libraries  []LibraryLock `json:"libraries"`
}

// Describe dry-runs a source for the store catalog. libraries are the
// library files of the same repository.
func (s *Service) Describe(ctx context.Context, source []byte, origin PluginOrigin, libraries []Library) (Description, error) {
	prepared, err := s.prepare(ctx, InstallRequest{Source: source, Origin: origin, Libraries: libraries})
	if err != nil {
		return Description{}, err
	}
	record := &PluginRecord{Descriptor: prepared.descriptor}
	description := Description{Subsystems: record.Subsystems(), Icon: record.Icon(), Libraries: prepared.descriptor.Libraries}
	if description.Subsystems == nil {
		description.Subsystems = []string{}
	}
	if description.Libraries == nil {
		description.Libraries = []LibraryLock{}
	}
	return description, nil
}

// Author returns the owner part of a plugin id.
func (manifest *Manifest) Author() string {
	owner, _, _ := strings.Cut(manifest.ID, "/")
	return owner
}

// InstallSQLite installs a source without a permission review.
func (s *Service) InstallSQLite(ctx context.Context, source []byte, origin PluginOrigin) (*PluginRecord, error) {
	return s.Install(ctx, InstallRequest{Source: source, Origin: origin})
}

// Install installs or updates a plugin. On update the order is: the old
// version's stop, data migrations, the new version's update, then start.
func (s *Service) Install(ctx context.Context, request InstallRequest) (*PluginRecord, error) {
	prepared, err := s.prepare(ctx, request)
	if err != nil {
		return nil, err
	}
	manifest := prepared.manifest
	permissions := manifest.Permissions(libraryApprovals(prepared.libraries))
	if request.ApprovedDigest != "" && request.ApprovedDigest != permissions.Digest {
		return nil, ErrPermissionsChanged
	}
	existing := prepared.existing
	existingCompatible := existing != nil && existing.Descriptor != nil && CheckAPI(existing.PluginAPI) == nil
	if existingCompatible && isDowngrade(existing.Version, manifest.Version) && !request.Force {
		return nil, fmt.Errorf("%w: installed %s, new %s", ErrDowngrade, existing.Version, manifest.Version)
	}
	if err := s.checkKeyConflicts(ctx, manifest.ID, prepared.descriptor); err != nil {
		return nil, err
	}
	waits, err := s.waitsForDocker(ctx, manifest)
	if err != nil {
		return nil, err
	}
	now := util.Now()
	installed := &PluginRecord{
		ID: manifest.ID, DisplayName: manifest.Name, Version: manifest.Version, PluginAPI: manifest.API,
		Description: manifest.Description, License: manifest.License, Homepage: manifest.Homepage,
		AllowHosts: append([]string{}, manifest.Hosts...), Unsafe: manifest.Unsafe, Disabled: waits,
		Descriptor: prepared.descriptor, Libraries: prepared.libraries, Source: append([]byte{}, request.Source...),
		Origin: request.Origin, InstalledAt: now, UpdatedAt: now,
	}
	var result *PluginRecord
	s.runOrdered(manifest.ID, func() {
		result, err = s.applyInstall(ctx, existing, installed)
	})
	return result, err
}

func (s *Service) applyInstall(ctx context.Context, existing, installed *PluginRecord) (*PluginRecord, error) {
	updating := existing != nil
	if updating {
		installed.InstalledAt = existing.InstalledAt
		installed.Disabled = installed.Disabled || existing.Disabled
		if !existing.Disabled && existing.Descriptor != nil && CheckAPI(existing.PluginAPI) == nil {
			s.stopProviders(ctx, existing, ReasonUpdate)
		}
		s.closePluginViews(existing.ID)
	}
	if err := s.writeRecord(ctx, installed); err != nil {
		return nil, err
	}
	if err := s.rebuild(ctx); err != nil {
		return nil, err
	}
	s.pool.Drop(installed.ID + "@")
	s.caches.drop(installed.ID)
	s.dropPrograms(installed.ID)
	previousKeys := []string{}
	if updating {
		previousKeys = existing.TypeKeys()
	}
	if err := s.removeTypes(ctx, droppedKeys(previousKeys, installed.TypeKeys())); err != nil {
		return nil, fmt.Errorf("delete providers of keys plugin %q dropped: %w", installed.ID, err)
	}
	s.notify(unionKeys(previousKeys, installed.TypeKeys())...)
	if installed.Disabled {
		return installed, nil
	}
	if updating {
		s.migrate(ctx, existing.Version, installed)
		s.runPluginHook(ctx, installed, HookUpdate, existing.Version)
		s.refreshDocker(installed, true)
		s.startProviders(ctx, installed, ReasonUpdate)
	} else {
		s.runPluginHook(ctx, installed, HookInstall, "")
		s.refreshDocker(installed, false)
		s.startProviders(ctx, installed, ReasonInstall)
	}
	return installed, nil
}

func (s *Service) refreshDocker(pluginRecord *PluginRecord, pullTags bool) {
	service := s.dockerHost()
	if service == nil {
		return
	}
	policy, declared, err := s.effectiveDockerPolicy(context.Background(), pluginRecord)
	if err != nil {
		s.getLogger().Warn("Docker budget not applied", "plugin", pluginRecord.ID, "error", err)
		return
	}
	if declared {
		service.Refresh(policy, pullTags)
	}
}

// checkKeyConflicts refuses provider keys another plugin serves.
func (s *Service) checkKeyConflicts(ctx context.Context, pluginID string, descriptor *Descriptor) error {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return err
	}
	claimed := map[string]bool{}
	for _, key := range descriptor.ProviderKeys {
		claimed[key] = true
	}
	for _, other := range records {
		if other.ID == pluginID {
			continue
		}
		for _, key := range other.TypeKeys() {
			if claimed[key] {
				return fmt.Errorf("%w: provider key %q belongs to plugin %q", ErrTypeKeyConflict, key, other.ID)
			}
		}
	}
	return nil
}

// migrate runs the data migrations between two versions for every
// provider of the plugin.
func (s *Service) migrate(ctx context.Context, fromVersion string, pluginRecord *PluginRecord) {
	descriptor := pluginRecord.Descriptor
	if descriptor == nil || len(descriptor.Migrations) == 0 {
		return
	}
	_, _, providers, _ := s.wiring()
	if providers == nil {
		return
	}
	target, err := ParseSemVer(pluginRecord.Version)
	if err != nil {
		return
	}
	for _, key := range pluginRecord.TypeKeys() {
		instances, err := providers.ListByType(ctx, key)
		if err != nil {
			s.getLogger().Error("Providers not listed for migration", "plugin", pluginRecord.ID, "type", key, "error", err.Error())
			continue
		}
		for _, instance := range instances {
			from := instance.MigratedVersion
			if from == "" {
				from = fromVersion
			}
			if err := s.migrateProvider(ctx, pluginRecord, instance, from, target); err != nil {
				s.getLogger().Error("Provider migration fails", "plugin", pluginRecord.ID, "provider_id", instance.ID, "error", err.Error())
			}
		}
	}
}

// RetryMigration runs the pending migrations of one provider again, after
// a failure.
func (s *Service) RetryMigration(ctx context.Context, instance *models.ProviderInstance) error {
	pluginRecord, err := s.Lookup(instance.TypeKey)
	if err != nil {
		return err
	}
	target, err := ParseSemVer(pluginRecord.Version)
	if err != nil {
		return err
	}
	from := instance.MigratedVersion
	if from == "" {
		from = "0.0.0"
	}
	var result error
	s.runOrdered(pluginRecord.ID, func() {
		result = s.migrateProvider(ctx, pluginRecord, instance, from, target)
	})
	return result
}

func (s *Service) migrateProvider(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, fromText string, target SemVer) error {
	from, err := ParseSemVer(fromText)
	if err != nil {
		from = SemVer{}
	}
	var steps []MigrationDescriptor
	for _, step := range pluginRecord.Descriptor.Migrations {
		version, err := ParseSemVer(step.Version)
		if err != nil {
			continue
		}
		if version.Compare(from) > 0 && version.Compare(target) <= 0 {
			steps = append(steps, step)
		}
	}
	_, store, providers, _ := s.wiring()
	if len(steps) == 0 {
		return providers.SetMigrating(ctx, instance.ID, false, "")
	}
	if err := providers.SetMigrating(ctx, instance.ID, true, ""); err != nil {
		return err
	}
	for _, step := range steps {
		// Every step starts from what the one before it saved.
		current, err := providers.Get(ctx, instance.ID)
		if err != nil {
			return err
		}
		stepContext, cancel := context.WithTimeout(ctx, migrationStepLimit)
		failure := s.runMigrationStep(stepContext, pluginRecord, current, store, step)
		cancel()
		if failure != nil {
			message := fmt.Sprintf("migration to %s failed: %s", step.Version, failure.Error())
			if err := providers.SetMigrating(ctx, instance.ID, true, message); err != nil {
				return err
			}
			return errors.New(message)
		}
		if err := providers.SetMigratedVersion(ctx, instance.ID, step.Version); err != nil {
			return err
		}
	}
	return providers.SetMigrating(ctx, instance.ID, false, "")
}

// The storage of a plugin remembers the last storage step it passed. Its
// providers share the storage, so each step runs once for all of them, also
// when a later part of the step fails and the operator retries.
const (
	migrationNamespace  = "\x00migrations"
	migrationStorageKey = "storage"
)

func (s *Service) migrateStorage(ctx context.Context, pluginID, version string, step func() error) error {
	stored, err := s.GetStorageSQLite(ctx, pluginID, migrationNamespace, migrationStorageKey)
	if err != nil {
		return err
	}
	if passed, ok := stored.(string); ok && mustVersion(passed).Compare(mustVersion(version)) >= 0 {
		return nil
	}
	if err := step(); err != nil {
		return err
	}
	return s.MarkStorageMigrated(ctx, pluginID, version)
}

// MarkStorageMigrated records the last storage step a plugin passed.
func (s *Service) MarkStorageMigrated(ctx context.Context, pluginID, version string) error {
	return s.SetStorageSQLite(ctx, pluginID, migrationNamespace, migrationStorageKey, version, 0)
}

// runMigrationStep runs one step for one provider. A failing credential is
// disabled and the others go on; a failing settings, storage or run part
// stops the provider's migration.
func (s *Service) runMigrationStep(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, store CredentialStore, step MigrationDescriptor) error {
	_, _, providers, _ := s.wiring()
	spec := callSpec{ctx: ctx, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindJob, timeout: migrationStepLimit, event: map[string]any{"job": "migration", "reason": step.Version}}
	logger := s.getLogger()
	if step.Credentials && store != nil {
		credentials, err := store.List(ctx, instance.ID)
		if err != nil {
			return err
		}
		for _, credential := range credentials {
			if done, _ := ParseSemVer(credential.MigratedVersion); credential.MigratedVersion != "" && done.Compare(mustVersion(step.Version)) >= 0 {
				continue
			}
			objectContext, cancel := context.WithTimeout(ctx, migrationObjectLimit)
			objectSpec := spec
			objectSpec.ctx = objectContext
			err := s.run(objectSpec, func(inv *invocation) error {
				function := inv.sb.declared.migrationFunction(step.Version, "credentials")
				data := inv.push(credential.Data)
				results, err := inv.callFunction(function, 1, inv.ctxValue(), data, inv.credentialValue(credential, ""))
				if err != nil {
					return err
				}
				if results[0] == lua.LNil {
					return nil
				}
				migrated, err := luavalue.ToMap(results[0])
				if err != nil {
					return fmt.Errorf("the step returns invalid data: %w", err)
				}
				_, err = inv.saveCredentialData(credential, migrated, nil)
				return err
			})
			cancel()
			if err != nil {
				reason := fmt.Sprintf("migration to %s failed: %s", step.Version, err.Error())
				logger.Warn("Credential migration fails", "plugin", pluginRecord.ID, "credential_id", credential.ID, "error", reason)
				if disableError := store.DisableByPlugin(ctx, credential.ID, truncateText(reason, maxStatusText)); disableError != nil {
					return disableError
				}
				continue
			}
			if err := store.SetMigratedVersion(ctx, credential.ID, step.Version); err != nil {
				return err
			}
		}
	}
	if step.Settings {
		saved, err := openSettings(ProviderSettings(instance.Config))
		if err != nil {
			return err
		}
		if len(saved) > 0 {
			if err := s.run(spec, func(inv *invocation) error {
				function := inv.sb.declared.migrationFunction(step.Version, "settings")
				results, err := inv.callFunction(function, 1, inv.ctxValue(), inv.push(saved))
				if err != nil {
					return err
				}
				if results[0] == lua.LNil {
					return nil
				}
				migrated, err := luavalue.ToMap(results[0])
				if err != nil {
					return fmt.Errorf("the step returns invalid settings: %w", err)
				}
				values := map[string]any{}
				if inv.provider.Settings != nil {
					maps.Copy(values, inv.provider.Settings.Defaults)
				}
				for key, value := range migrated {
					if value == nil {
						delete(values, key)
						continue
					}
					values[key] = value
				}
				return inv.replaceSettings(values)
			}); err != nil {
				return err
			}
			// The rest of the step reads the new settings.
			current, err := providers.Get(ctx, instance.ID)
			if err != nil {
				return err
			}
			spec.instance = current
		}
	}
	if step.Storage {
		if err := s.migrateStorage(ctx, pluginRecord.ID, step.Version, func() error {
			return s.run(spec, func(inv *invocation) error {
				_, err := inv.callFunction(inv.sb.declared.migrationFunction(step.Version, "storage"), 0, inv.ctxValue())
				return err
			})
		}); err != nil {
			return err
		}
	}
	if step.Run {
		if err := s.run(spec, func(inv *invocation) error {
			_, err := inv.callFunction(inv.sb.declared.migrationFunction(step.Version, "run"), 0, inv.ctxValue())
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func mustVersion(text string) SemVer {
	version, _ := ParseSemVer(text)
	return version
}

// migrationFunction returns one function of a migration step.
func (d *declarations) migrationFunction(version, part string) *lua.LFunction {
	for _, step := range d.migrations {
		if step.descriptor.Version != version {
			continue
		}
		switch part {
		case "credentials":
			return step.credentials
		case "settings":
			return step.settings
		case "storage":
			return step.storage
		case "run":
			return step.run
		}
	}
	return nil
}

// DeleteSQLite removes a plugin: provider stop hooks first, then the
// providers (keeping credentials as orphans), the uninstall hook, the
// Docker objects and the row.
func (s *Service) DeleteSQLite(ctx context.Context, pluginID string) error {
	existing, err := s.GetSQLite(ctx, pluginID)
	if err != nil {
		return err
	}
	var result error
	s.runOrdered(pluginID, func() {
		result = s.applyDelete(ctx, existing)
	})
	return result
}

func (s *Service) applyDelete(ctx context.Context, existing *PluginRecord) error {
	active := !existing.Disabled && existing.Descriptor != nil && CheckAPI(existing.PluginAPI) == nil
	if active {
		s.stopProviders(ctx, existing, ReasonUninstall)
	}
	s.closePluginViews(existing.ID)
	if err := s.removeTypes(ctx, existing.TypeKeys()); err != nil {
		return fmt.Errorf("delete providers of plugin %q: %w", existing.ID, err)
	}
	if active {
		s.runPluginHook(ctx, existing, HookUninstall, "")
	}
	if err := s.removeDockerObjects(ctx, existing); err != nil {
		return err
	}
	if err := s.database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		affected, err := query.Delete[record.Plugin](ctx, transaction, clause.Eq{Column: "id", Value: existing.ID})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return fmt.Errorf("plugin %q: %w", existing.ID, apierrors.ErrNotFound)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := s.DeletePluginStorageSQLite(ctx, existing.ID); err != nil {
		s.getLogger().Warn("Plugin storage cleanup fails", "plugin", existing.ID, "error", err.Error())
	}
	if err := s.rebuild(ctx); err != nil {
		return err
	}
	s.pool.Drop(existing.ID + "@")
	s.caches.drop(existing.ID)
	s.dropPrograms(existing.ID)
	s.logMu.Lock()
	delete(s.crashes, existing.ID)
	s.logMu.Unlock()
	s.notify(existing.TypeKeys()...)
	return nil
}

// SetDisabled turns a plugin off or on. Off runs stop with reason disable
// and stops its containers; on runs start with reason enable.
func (s *Service) SetDisabled(ctx context.Context, pluginID string, disabled bool) (*PluginRecord, error) {
	existing, err := s.GetSQLite(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if existing.Disabled == disabled {
		return existing, nil
	}
	if !disabled {
		if err := CheckAPI(existing.PluginAPI); err != nil || existing.Descriptor == nil {
			return nil, fmt.Errorf("plugin %q needs an update for this router: %w", pluginID, err)
		}
		waits, err := s.waitsForDocker(ctx, existing.Manifest())
		if err != nil {
			return nil, err
		}
		if waits {
			return nil, ErrDockerUnconfigured
		}
	}
	updated := *existing
	updated.Disabled = disabled
	updated.UpdatedAt = util.Now()
	var result error
	s.runOrdered(pluginID, func() {
		if disabled {
			s.stopProviders(ctx, existing, ReasonDisable)
			s.stopDocker(existing)
			s.closePluginViews(pluginID)
		}
		if err := s.writeRecord(ctx, &updated); err != nil {
			result = err
			return
		}
		if err := s.rebuild(ctx); err != nil {
			result = err
			return
		}
		s.pool.Drop(pluginID + "@")
		s.notify(updated.TypeKeys()...)
		if !disabled {
			s.refreshDocker(&updated, false)
			s.startProviders(ctx, &updated, ReasonEnable)
		}
	})
	if result != nil {
		return nil, result
	}
	s.getLogger().Info("Plugin admin state changed", "plugin", pluginID, "reason", map[bool]string{true: "disabled", false: "enabled"}[disabled])
	return &updated, nil
}

// disableDockerPlugins disables every enabled plugin that declares Docker,
// after the Docker host is removed.
func (s *Service) disableDockerPlugins(ctx context.Context) error {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return err
	}
	var failures error
	for _, pluginRecord := range records {
		if pluginRecord.Disabled || pluginRecord.Manifest().Docker == nil {
			continue
		}
		_, err := s.SetDisabled(ctx, pluginRecord.ID, true)
		failures = errors.Join(failures, err)
	}
	return failures
}

// Permissions returns what the operator approved for a plugin.
func (s *Service) Permissions(pluginRecord *PluginRecord) (Permissions, error) {
	return pluginRecord.Permissions(), nil
}

// PluginForType returns the installed plugin that declares a provider key,
// enabled or not, or nil.
func (s *Service) PluginForType(ctx context.Context, typeKey string) (*PluginRecord, error) {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return nil, err
	}
	for _, pluginRecord := range records {
		for _, key := range pluginRecord.TypeKeys() {
			if key == typeKey {
				return pluginRecord, nil
			}
		}
	}
	return nil, nil
}
