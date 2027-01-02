package luaplugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/statepool"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"gorm.io/gorm"
)

// Size limits of plugin files.
const (
	maxPluginSource  = pluginspec.PluginSourceBytes
	maxLibrarySource = pluginspec.PluginSourceBytes
	maxBundleSource  = pluginspec.BundleSourceBytes
)

// PluginOrigin describes where a plugin was installed from.
type PluginOrigin struct {
	RepoID string `json:"repo_id"`
	Path   string `json:"path"`
	Commit string `json:"commit,omitempty"`
	Manual bool   `json:"manual"`
}

// PluginRecord is one installed plugin.
type PluginRecord struct {
	ID          string       `json:"id"`
	DisplayName string       `json:"display_name"`
	Version     string       `json:"version"`
	PluginAPI   string       `json:"plugin_api_version"`
	Description string       `json:"description"`
	License     string       `json:"license"`
	Homepage    string       `json:"homepage,omitempty"`
	AllowHosts  []string     `json:"allow_hosts"`
	Unsafe      bool         `json:"unsafe"`
	Disabled    bool         `json:"disabled"`
	Descriptor  *Descriptor  `json:"descriptor"`
	Libraries   []Library    `json:"-"`
	Source      []byte       `json:"-"`
	Origin      PluginOrigin `json:"origin"`
	InstalledAt time.Time    `json:"installed_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	// legacyTypeKeys are the provider keys of a 2.x row, which has no
	// descriptor. The plugin serves nothing, but it still owns its
	// providers and their credentials until a 3.0 version replaces it.
	legacyTypeKeys []string
}

// TypeKeys lists the provider keys of the plugin.
func (record *PluginRecord) TypeKeys() []string {
	if record.Descriptor == nil {
		return append([]string{}, record.legacyTypeKeys...)
	}
	return append([]string{}, record.Descriptor.ProviderKeys...)
}

// ProxySourceKeys lists the proxy source keys of the plugin.
func (record *PluginRecord) ProxySourceKeys() []string {
	if record.Descriptor == nil {
		return []string{}
	}
	return append([]string{}, record.Descriptor.ProxySourceKeys...)
}

// Provider returns the descriptor of one provider key.
func (record *PluginRecord) Provider(key string) *ProviderDescriptor {
	if record.Descriptor == nil {
		return nil
	}
	return record.Descriptor.Providers[key]
}

// Subsystems lists what the plugin serves: "providers" and "proxies".
func (record *PluginRecord) Subsystems() []string {
	subsystems := []string{}
	if len(record.TypeKeys()) > 0 {
		subsystems = append(subsystems, "providers")
	}
	if len(record.ProxySourceKeys()) > 0 {
		subsystems = append(subsystems, "proxies")
	}
	return subsystems
}

// Icon returns the plugin icon, or the first provider icon.
func (record *PluginRecord) Icon() string {
	if record.Descriptor == nil {
		return ""
	}
	if record.Descriptor.Manifest.Icon != "" {
		return record.Descriptor.Manifest.Icon
	}
	for _, key := range record.Descriptor.ProviderKeys {
		if icon := record.Descriptor.Providers[key].Icon; icon != "" {
			return icon
		}
	}
	return ""
}

// Manifest returns the stored manifest.
func (record *PluginRecord) Manifest() *Manifest {
	if record.Descriptor == nil {
		return &Manifest{ID: record.ID, Version: record.Version, API: record.PluginAPI, Hosts: record.AllowHosts}
	}
	manifest := record.Descriptor.Manifest
	return &manifest
}

// LibraryLocks lists the locked libraries of the plugin.
func (record *PluginRecord) LibraryLocks() []LibraryLock {
	if record.Descriptor == nil {
		return []LibraryLock{}
	}
	return append([]LibraryLock{}, record.Descriptor.Libraries...)
}

// Permissions returns what the operator approved for the plugin.
func (record *PluginRecord) Permissions() Permissions {
	return record.Manifest().Permissions(libraryApprovals(record.Libraries))
}

func libraryApprovals(libraries []Library) map[string]string {
	result := map[string]string{}
	for _, library := range libraries {
		result[library.ID] = library.Version + " " + SourceDigest(library.Source)[:12] + " " + library.Origin
	}
	return result
}

// LogEntry is one plugin log line read back from the events database.
type LogEntry struct {
	At       time.Time         `json:"at"`
	Severity int               `json:"severity"`
	Message  string            `json:"message"`
	Keys     map[string]string `json:"keys"`
}

// CrashEntry is one recorded plugin crash.
type CrashEntry struct {
	At      time.Time `json:"at"`
	TypeKey string    `json:"type_key"`
	Cause   string    `json:"cause"`
}

// Limits are the runtime limits of plugin states.
type Limits struct {
	StateMemory   int64
	StateRetained int64
	PluginIdle    int64
	StateIdle     time.Duration
	IdlePerBucket int
}

// DefaultLimits are the limits without configuration.
var DefaultLimits = Limits{
	StateMemory:   128 << 20,
	StateRetained: 16 << 20,
	PluginIdle:    256 << 20,
	StateIdle:     5 * time.Minute,
	IdlePerBucket: 16,
}

// Service owns the plugin registry, the Lua states and every call into a
// plugin. Plugin rows live in SQLite; the registry rebuilds from them after
// every change.
type Service struct {
	database *gorm.DB
	cache    *gorm.DB

	mu            sync.RWMutex
	registry      map[string]*PluginRecord
	disabledTypes map[string]bool
	sources       map[string]*PluginRecord
	programs      map[string]*program

	eventsService *events.Service

	logMu   sync.Mutex
	crashes map[string][]CrashEntry

	pool *statepool.Pool[*sandbox]
	// closed stops pooling. runs counts calls still inside run, so Close
	// can wait for them before the final Drop.
	closed  atomic.Bool
	closeMu sync.Mutex
	runs    sync.WaitGroup

	limitsMu      sync.RWMutex
	runtimeLimits Limits
	clockSource   stdlib.Clock

	// wiringMu guards every wiring field set after construction.
	wiringMu         sync.RWMutex
	logger           *slog.Logger
	onChanged        func(typeKey string)
	providersEnabled func(ctx context.Context, typeKeys []string) (bool, error)
	onTypesRemoved   func(ctx context.Context, typeKeys []string) error
	healthTrigger    HealthTrigger
	markDead         func(url, reason string) bool
	proxyService     *proxypool.Service
	directIPv6       netguard.IPv6Setting
	blobStore        *blobstore.Store
	maxUploadBytes   func(ctx context.Context) (int64, error)
	fetchRemoteURLs  func(ctx context.Context) (bool, error)
	credentials      CredentialStore
	providers        ProviderDirectory
	usage            UsageRecorder
	docker           DockerHost
	jobTrigger       func(providerID, job string) error
	modelMissing     func(providerID, model string)
	credentialsReset func(ctx context.Context, providerID string, credentialIDs []string, perCredential bool)
	libraryResolver  LibraryResolver
	mock             http.RoundTripper
	removeCredential func(ctx context.Context, id string) error

	// background runs detached hooks and the outbox worker; shutdown waits
	// for it.
	background       sync.WaitGroup
	backgroundMu     sync.Mutex
	backgroundCtx    context.Context
	backgroundCancel context.CancelFunc
	outboxWake       chan struct{}
	outboxOnce       sync.Once

	// catalogs remember per provider which credential lists which model and
	// the meter group of each model.
	catalogs *catalogIndex

	lifecycle lifecycleOrder
	sticky    stickyCredentials
	refreshes singleFlight
	limiter   *concurrencyLimiter
	locks     *namedLocks
	caches    *pluginCaches
	views     *viewManager
	topics    *topicHub
}

// SetHealthTrigger wires background credential tests after failures.
func (s *Service) SetHealthTrigger(trigger HealthTrigger) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.healthTrigger = trigger
}

// SetMarkDead wires proxy fault reports.
func (s *Service) SetMarkDead(mark func(url, reason string) bool) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.markDead = mark
}

// SetProxyService wires the proxy pool.
func (s *Service) SetProxyService(proxyService *proxypool.Service) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.proxyService = proxyService
}

// SetDirectIPv6 wires the network setting of direct connections.
func (s *Service) SetDirectIPv6(setting netguard.IPv6Setting) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.directIPv6 = setting
}

// SetBlobStore wires the transient blob store for media handles and fetches.
func (s *Service) SetBlobStore(store *blobstore.Store) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.blobStore = store
}

// SetMaxUploadBytes wires the dynamic per-upload size limit lookup.
func (s *Service) SetMaxUploadBytes(lookup func(ctx context.Context) (int64, error)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.maxUploadBytes = lookup
}

// SetFetchRemoteURLs wires the toggle permitting ctx.blobs:fetch downloads.
func (s *Service) SetFetchRemoteURLs(lookup func(ctx context.Context) (bool, error)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.fetchRemoteURLs = lookup
}

// SetCredentialStore wires credential storage.
func (s *Service) SetCredentialStore(store CredentialStore) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.credentials = store
}

// SetProviderDirectory wires provider instance lookups.
func (s *Service) SetProviderDirectory(directory ProviderDirectory) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.providers = directory
}

// SetMockTransport sends every plugin request through transport, for the
// plugin test runner. The hosts check still applies.
func (s *Service) SetMockTransport(transport http.RoundTripper) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.mock = transport
}

func (s *Service) mockTransport() http.RoundTripper {
	s.wiringMu.RLock()
	defer s.wiringMu.RUnlock()
	return s.mock
}

// SetCredentialRemover wires the removal of a credential the runtime
// created, used when on_create raises.
func (s *Service) SetCredentialRemover(remove func(ctx context.Context, id string) error) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.removeCredential = remove
}

// SetDocker wires the Docker host.
func (s *Service) SetDocker(service DockerHost) {
	s.wiringMu.Lock()
	s.docker = service
	s.wiringMu.Unlock()
	if hooker, ok := service.(interface {
		SetConnectionRemovedHook(dockerhost.ConnectionRemovedHook)
	}); ok {
		hooker.SetConnectionRemovedHook(s.disableDockerPlugins)
	}
}

func (s *Service) dockerHost() DockerHost {
	s.wiringMu.RLock()
	defer s.wiringMu.RUnlock()
	return s.docker
}

// SetUsageRecorder wires the usage engine.
func (s *Service) SetUsageRecorder(recorder UsageRecorder) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.usage = recorder
}

// SetLogger wires structured logging.
func (s *Service) SetLogger(logger *slog.Logger) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.logger = logger
}

// SetOnChanged registers a callback fired with every affected provider key
// after install, update, delete, enable and disable.
func (s *Service) SetOnChanged(callback func(typeKey string)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.onChanged = callback
}

// SetOnTypesRemoved registers the callback that deletes the providers of
// keys no plugin serves any more.
func (s *Service) SetOnTypesRemoved(callback func(ctx context.Context, typeKeys []string) error) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.onTypesRemoved = callback
}

// SetProvidersEnabled wires the check whether any provider of the given
// keys is enabled.
func (s *Service) SetProvidersEnabled(check func(ctx context.Context, typeKeys []string) (bool, error)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.providersEnabled = check
}

// SetLimits replaces the runtime limits of states.
func (s *Service) SetLimits(limits Limits) {
	s.limitsMu.Lock()
	s.runtimeLimits = limits
	s.limitsMu.Unlock()
	s.pool.SetOptions(s.poolOptions(limits))
}

func (s *Service) limits() Limits {
	s.limitsMu.RLock()
	defer s.limitsMu.RUnlock()
	return s.runtimeLimits
}

func (s *Service) clock() stdlib.Clock {
	s.limitsMu.RLock()
	defer s.limitsMu.RUnlock()
	return s.clockSource
}

// SetClock replaces the clock, for tests.
func (s *Service) SetClock(clock stdlib.Clock) {
	s.limitsMu.Lock()
	defer s.limitsMu.Unlock()
	s.clockSource = clock
}

func (s *Service) poolOptions(limits Limits) statepool.Options {
	return statepool.Options{
		MaximumIdle: limits.IdlePerBucket,
		IdleTimeout: limits.StateIdle,
		GroupBudget: limits.PluginIdle,
		KeepWarm:    s.bucketWarm,
	}
}

func (s *Service) wiring() (logger *slog.Logger, credentials CredentialStore, providers ProviderDirectory, usage UsageRecorder) {
	s.wiringMu.RLock()
	defer s.wiringMu.RUnlock()
	return s.logger, s.credentials, s.providers, s.usage
}

func (s *Service) getLogger() *slog.Logger {
	s.wiringMu.RLock()
	defer s.wiringMu.RUnlock()
	if s.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.logger
}

func (s *Service) pluginIdle(ctx context.Context, record *PluginRecord) (bool, error) {
	s.wiringMu.RLock()
	check := s.providersEnabled
	s.wiringMu.RUnlock()
	keys := record.TypeKeys()
	if check == nil || len(keys) == 0 {
		return false, nil
	}
	enabled, err := check(ctx, keys)
	if err != nil {
		return false, fmt.Errorf("check providers of plugin %q: %w", record.ID, err)
	}
	return !enabled, nil
}

func (s *Service) removeTypes(ctx context.Context, typeKeys []string) error {
	s.wiringMu.RLock()
	callback := s.onTypesRemoved
	s.wiringMu.RUnlock()
	if callback == nil || len(typeKeys) == 0 {
		return nil
	}
	return callback(ctx, typeKeys)
}

func (s *Service) notify(keys ...string) {
	s.wiringMu.RLock()
	callback := s.onChanged
	s.wiringMu.RUnlock()
	if callback == nil {
		return
	}
	for _, key := range keys {
		callback(key)
	}
}

// rebuild reloads the registry from the plugin rows.
func (s *Service) rebuild(ctx context.Context) error {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return err
	}
	registry := map[string]*PluginRecord{}
	disabled := map[string]bool{}
	sources := map[string]*PluginRecord{}
	livePrograms := map[string]struct{}{}
	for _, record := range records {
		compatible := CheckAPI(record.PluginAPI) == nil && record.Descriptor != nil
		if compatible {
			livePrograms[record.ID+"@"+record.Version] = struct{}{}
		}
		if record.Disabled {
			for _, key := range record.TypeKeys() {
				disabled[key] = true
			}
			continue
		}
		if !compatible {
			s.getLogger().Warn("Plugin API is incompatible", "plugin_id", record.ID, "version", record.Version, "reason", Compatibility(record.PluginAPI).Reason)
			continue
		}
		for _, key := range record.TypeKeys() {
			if previous, exists := registry[key]; exists {
				return fmt.Errorf("provider key %q is declared by plugins %q and %q: uninstall one", key, previous.ID, record.ID)
			}
			registry[key] = record
		}
		for _, key := range record.ProxySourceKeys() {
			sources[QualifiedSourceKey(record.ID, key)] = record
		}
	}
	s.mu.Lock()
	s.registry = registry
	s.disabledTypes = disabled
	s.sources = sources
	// Keep compiled programs for installed compatible versions, including
	// disabled plugins. Replacing the map would recompile every other
	// plugin on a single install.
	if s.programs == nil {
		s.programs = map[string]*program{}
	}
	for key := range s.programs {
		if _, ok := livePrograms[key]; !ok {
			delete(s.programs, key)
		}
	}
	s.mu.Unlock()
	s.pruneCompileCache()
	return nil
}

// Lookup returns the plugin serving a provider key.
func (s *Service) Lookup(typeKey string) (*PluginRecord, error) {
	s.mu.RLock()
	record, ok := s.registry[typeKey]
	disabled := s.disabledTypes[typeKey]
	s.mu.RUnlock()
	if ok {
		return record, nil
	}
	if disabled {
		return nil, fmt.Errorf("plugin for provider key %q is disabled: %w", typeKey, ErrPluginDisabled)
	}
	return nil, fmt.Errorf("no plugin declares provider key %q", typeKey)
}

// ProviderDescriptor returns the declaration of an enabled provider key.
func (s *Service) ProviderDescriptor(typeKey string) (*PluginRecord, *ProviderDescriptor, error) {
	record, err := s.Lookup(typeKey)
	if err != nil {
		return nil, nil, err
	}
	provider := record.Provider(typeKey)
	if provider == nil {
		return nil, nil, fmt.Errorf("plugin %q does not declare provider key %q", record.ID, typeKey)
	}
	return record, provider, nil
}

// TypeDisabled reports whether a provider key belongs to a disabled plugin.
func (s *Service) TypeDisabled(typeKey string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.disabledTypes[typeKey]
}

// CredentialsEnabled reports whether a provider uses credentials.
func (s *Service) CredentialsEnabled(typeKey string) bool {
	_, provider, err := s.ProviderDescriptor(typeKey)
	return err == nil && provider.Credentials != nil
}

// CredentialsRenewable reports whether a provider renews lapsed tokens
// (credentials.refresh).
func (s *Service) CredentialsRenewable(typeKey string) bool {
	_, provider, err := s.ProviderDescriptor(typeKey)
	return err == nil && provider.Credentials != nil && provider.Credentials.Refresh
}

// billingOf returns how requests on a credential are paid: the kind the
// plugin set on it, else the kind the provider declares.
func (provider *ProviderDescriptor) billingOf(credential *models.Credential) string {
	if credential.Billing != "" || provider == nil || provider.Credentials == nil {
		return cmp.Or(credential.Billing, BillingMetered)
	}
	return provider.Credentials.Billing
}

// CredentialBilling returns how requests on a credential of a provider key
// are paid. Credentials without an enabled plugin are metered.
func (s *Service) CredentialBilling(typeKey string, credential *models.Credential) string {
	_, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		provider = nil
	}
	return provider.billingOf(credential)
}

// ProxiesEnabled reports whether a provider shows the proxy switch.
func (s *Service) ProxiesEnabled(typeKey string) bool {
	_, provider, err := s.ProviderDescriptor(typeKey)
	return err == nil && provider.Proxy != nil
}

// HasHandler reports whether a provider declares a handler.
func (s *Service) HasHandler(typeKey, handler string) bool {
	_, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return false
	}
	switch handler {
	case "test_credential":
		return provider.TestCredential
	case "test_model":
		return provider.TestModel
	}
	return provider.Serves(handler)
}

// Jobs returns the job schedules of a provider key.
func (s *Service) Jobs(typeKey string) map[string]JobDescriptor {
	_, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return nil
	}
	return provider.Jobs
}

// HealthCooldown returns the minimum time between automatic credential
// tests of one credential.
func (s *Service) HealthCooldown(typeKey string) time.Duration {
	_, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return defaultTestCooldown
	}
	return provider.TestCooldown
}

// ProxyHints returns the proxy routing defaults and recommendations of a provider key.
func (s *Service) ProxyHints(typeKey string) models.ProviderProxyHints {
	_, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil || provider.Proxy == nil {
		return models.ProviderProxyHints{}
	}
	direct, auto := provider.Proxy.DirectFallback, provider.Proxy.AutoPool
	return models.ProviderProxyHints{
		DefaultCountries:    provider.Proxy.Countries,
		AllowDirectFallback: &direct,
		AllowAutoPool:       &auto,
	}
}

// Icon returns the icon of a provider key.
func (s *Service) Icon(typeKey string) string {
	record, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return ""
	}
	if provider.Icon != "" {
		return provider.Icon
	}
	return record.Icon()
}

// Registered returns the enabled provider keys, sorted.
func (s *Service) Registered() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.registry))
	for key := range s.registry {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// QualifiedSourceKey names a proxy source uniquely across plugins.
func QualifiedSourceKey(pluginID, key string) string {
	return pluginID + ":" + key
}

// ProxySourceKeys lists the qualified keys of every enabled proxy source.
func (s *Service) ProxySourceKeys() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.sources))
	for key := range s.sources {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func unionKeys(first, second []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, list := range [][]string{first, second} {
		for _, key := range list {
			if !seen[key] {
				seen[key] = true
				result = append(result, key)
			}
		}
	}
	return result
}

func droppedKeys(previous, current []string) []string {
	kept := map[string]bool{}
	for _, key := range current {
		kept[key] = true
	}
	var dropped []string
	for _, key := range previous {
		if !kept[key] {
			dropped = append(dropped, key)
		}
	}
	return dropped
}

func (s *Service) recordCrash(pluginID, typeKey, cause string) {
	const maxCrashEntries = 50
	s.logMu.Lock()
	entries := s.crashes[pluginID]
	if len(entries) >= maxCrashEntries {
		entries = append([]CrashEntry{}, entries[len(entries)-maxCrashEntries+1:]...)
	}
	entries = append(entries, CrashEntry{At: time.Now(), TypeKey: typeKey, Cause: cause})
	s.crashes[pluginID] = entries
	s.logMu.Unlock()
	s.getLogger().Error("Plugin crashes", "plugin", pluginID, "type", typeKey, "error", cause)
}

// Logs returns recent plugin log lines, newest first, at most 100.
func (s *Service) Logs(ctx context.Context, pluginID string) ([]LogEntry, error) {
	if s.eventsService == nil {
		return nil, errors.New("plugin log persistence is not configured")
	}
	entries, err := s.eventsService.Query(ctx, events.Query{
		Filters: []events.KeyFilter{{Key: "plugin", Value: &pluginID}},
		Limit:   100,
	})
	if err != nil {
		return nil, err
	}
	result := make([]LogEntry, 0, len(entries))
	for _, entry := range entries {
		keys := make(map[string]string, len(entry.Keys))
		for _, key := range entry.Keys {
			if key.Value != nil {
				keys[key.Key] = *key.Value
			}
		}
		result = append(result, LogEntry{At: entry.Timestamp, Severity: entry.Severity, Message: entry.Message, Keys: keys})
	}
	return result, nil
}

// Crashes returns the recent crashes of a plugin, never nil.
func (s *Service) Crashes(pluginID string) []CrashEntry {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	return append([]CrashEntry{}, s.crashes[pluginID]...)
}
