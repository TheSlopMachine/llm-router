package provider

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"

	stdErrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// Change describes a provider mutation for downstream cache invalidation.
// DiscoveryChanged is true when the provider was deleted or its upstream
// discovery target (base_url or non-automation settings) changed. Deleted is
// true when the provider and its keys are gone, also when a network peer
// keeps offering its id.
type Change struct {
	ProviderID       string
	DiscoveryChanged bool
	Deleted          bool
}

// GormService manages provider instances on the SQLite handle. It owns the
// provider registry: built-in Go adapters, the Lua plugin service for
// plugin-backed types, and the change callback. Every statement runs
// through internal/db/query with typed clauses.
type GormService struct {
	database   *db.Database
	luaService *luaplugin.Service

	mutex      sync.RWMutex
	goAdapters map[string]GoAdapter

	onChanged     func(Change)
	networkOffers func(providerID string) bool
	logger        *slog.Logger
}

// NewGorm constructs a GORM-backed provider service on the SQLite handle.
// Construction performs no I/O.
func NewGorm(database *db.Database) *GormService {
	return &GormService{
		database:   database,
		goAdapters: map[string]GoAdapter{},
	}
}

// SetLogger wires structured logging for CRUD.
func (s *GormService) SetLogger(l *slog.Logger) { s.logger = l }

// SetLuaService wires the Lua plugin service for plugin-backed types and
// gives the runtime this service as its provider directory.
func (s *GormService) SetLuaService(service *luaplugin.Service) {
	s.luaService = service
	if service != nil {
		service.SetProviderDirectory(s.Directory())
	}
}

// LuaService returns the wired Lua plugin service, if any.
func (s *GormService) LuaService() *luaplugin.Service { return s.luaService }

// Icon returns the icon of a provider instance: its own icon when set,
// otherwise the icon declared by its plugin type, otherwise empty.
func (s *GormService) Icon(instance *models.ProviderInstance) string {
	if instance.IconURL != "" || s.luaService == nil {
		return instance.IconURL
	}
	return s.luaService.Icon(instance.TypeKey)
}

// SetOnChanged registers a callback fired after provider create/update/delete.
func (s *GormService) SetOnChanged(function func(Change)) { s.onChanged = function }

func (s *GormService) notifyChanged(change Change) {
	if s.onChanged != nil {
		s.onChanged(change)
	}
}

func discoveryConfigChanged(before, after record.ProviderInstance) bool {
	if !optionalStringEqual(before.BaseURL, after.BaseURL) {
		return true
	}
	return !reflect.DeepEqual(discoverySettings(before.Settings), discoverySettings(after.Settings))
}

func optionalStringEqual(first, second *string) bool {
	if first == nil && second == nil {
		return true
	}
	if first == nil || second == nil {
		return false
	}
	return *first == *second
}

func discoverySettings(settings map[string]any) map[string]any {
	if len(settings) == 0 {
		return nil
	}
	filtered := make(map[string]any, len(settings))
	for key, value := range settings {
		if slices.Contains(ModelAutomationKeys, key) {
			continue
		}
		filtered[key] = value
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// notifyProviderDisabled fires the plugin deinitialize hook for a provider
// that left the enabled state. It is a no-op without a wired Lua service.
// Update and Delete are the only callers: every disable transition
// funnels through one of them, so the hook fires exactly once
// per transition and never from a second source.
func (s *GormService) notifyProviderDisabled(snapshot *models.ProviderInstance) {
	if s.luaService == nil {
		return
	}
	s.luaService.NotifyProviderDisabled(snapshot)
}

// CreateOptions holds parameters for creating a provider instance.
type CreateOptions struct {
	Name      string
	TypeKey   string
	Qualifier string
	Config    map[string]any
	IconURL   string
}

// UpdateOptions holds mutable provider fields.
type UpdateOptions struct {
	Name     string
	Config   map[string]any
	IconURL  string
	Disabled *bool
}

// configBaseURL reads the raw base_url from a provider config map.
func configBaseURL(config map[string]any) string {
	if config == nil {
		return ""
	}
	value, _ := config["base_url"].(string)
	return value
}

// orderProvidersByIdentifier sorts provider rows by primary key.
func orderProvidersByIdentifier() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "id"}}}}
}

// requireHandle fails closed when either SQLite handle is missing.
func (s *GormService) requireHandle() (*db.Database, error) {
	if s == nil || s.database == nil || s.database.Handle == nil || s.database.Cache == nil {
		return nil, fmt.Errorf("provider sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.database, nil
}

// Create persists a new provider instance with a generated unique
// identifier. Validation mirrors the previous path: name and type key are
// required, the type key carries no slash or colon, custom rows normalize
// base_url. Singleton plugin types reuse the existing bare row instead of
// creating a duplicate. A network-backed row with the new provider's id
// becomes that provider in place. One transaction holds the reuse check,
// the uniqueness loop, and the insert on the transaction handle only.
func (s *GormService) Create(ctx context.Context, options CreateOptions) (*models.ProviderInstance, error) {
	name := strings.TrimSpace(options.Name)
	typeKey := strings.TrimSpace(options.TypeKey)
	qualifier := strings.TrimSpace(options.Qualifier)
	iconURL := strings.TrimSpace(options.IconURL)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(name) > 100 {
		return nil, fmt.Errorf("name must be 100 characters or less")
	}
	if typeKey == "" {
		return nil, fmt.Errorf("type_key is required")
	}
	if strings.Contains(typeKey, "/") || strings.Contains(typeKey, ":") {
		return nil, fmt.Errorf("type_key must not contain '/' or ':'")
	}
	configuration := cloneProviderConfig(options.Config)
	if err := s.validateProviderProxyConfig(typeKey, configuration); err != nil {
		return nil, err
	}
	if typeKey == TypeCustom {
		normalized, err := models.NormalizeBaseURL(configBaseURL(configuration))
		if err != nil {
			return nil, err
		}
		configuration[providerConfigBaseURLKey] = normalized
	}
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	var result *models.ProviderInstance
	adopted := false
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		now := util.Now()
		candidate := &models.ProviderInstance{
			Name:      name,
			TypeKey:   typeKey,
			Qualifier: qualifier,
			Config:    configuration,
			IconURL:   iconURL,
			CreatedAt: now,
			UpdatedAt: now,
		}
		base := baseProviderID(typeKey, qualifier, name)
		existing, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: base})
		switch {
		case err == nil && existing.TypeKey == TypeNetwork:
			result, err = adoptInTransaction(ctx, transaction, existing, candidate)
			adopted = true
			return err
		case err == nil && typeKey != TypeCustom && qualifier == "":
			if s.logger != nil {
				s.logger.Debug("Provider singleton reused", "provider_id", existing.ID, "type", typeKey)
			}
			result = providerModelFromRecord(existing)
			return nil
		case err != nil && !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound):
			return db.Translate(err)
		}
		identifier, err := s.uniqueProviderIDInTransaction(ctx, transaction, typeKey, qualifier, name)
		if err != nil {
			return err
		}
		candidate.ID = identifier
		row := providerRecordFromModel(candidate)
		if err := query.Create(ctx, transaction, &row); err != nil {
			return db.Translate(err)
		}
		result = providerModelFromRecord(row)
		return nil
	}); err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider create fails", "type", typeKey, "error", err)
		}
		return nil, err
	}
	if s.logger != nil {
		if adopted {
			s.logger.Info("Provider adopted", "provider_id", result.ID, "type", typeKey)
		} else {
			s.logger.Info("Provider created", "provider_id", result.ID, "type", typeKey)
		}
	}
	s.notifyChanged(Change{ProviderID: result.ID, DiscoveryChanged: adopted})
	return result, nil
}

// Restore writes a backup provider under its own identifier: a new row, or
// the stored row with the backup's name, configuration, icon and disabled
// state. A stored row keeps its UI flags and creation time. A stored row of
// another type fails with the already-exists sentinel.
func (s *GormService) Restore(ctx context.Context, instance *models.ProviderInstance) error {
	if instance == nil || strings.TrimSpace(instance.ID) == "" {
		return fmt.Errorf("provider identifier is required: %w", apierrors.ErrInvalidInput)
	}
	name := strings.TrimSpace(instance.Name)
	if name == "" || len(name) > 100 {
		return fmt.Errorf("provider %q: name must be 1 to 100 characters: %w", instance.ID, apierrors.ErrInvalidInput)
	}
	configuration := cloneProviderConfig(instance.Config)
	if _, err := models.ParseProviderProxyConfig(configuration); err != nil {
		return fmt.Errorf("%s: %w", err.Error(), apierrors.ErrInvalidInput)
	}
	if instance.TypeKey == TypeCustom {
		normalized, err := models.NormalizeBaseURL(configBaseURL(configuration))
		if err != nil {
			return err
		}
		configuration[providerConfigBaseURLKey] = normalized
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	identifier := strings.TrimSpace(instance.ID)
	discoveryChanged := false
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		now := util.Now()
		candidate := *instance
		candidate.ID = identifier
		candidate.Name = name
		candidate.Config = configuration
		candidate.IconURL = strings.TrimSpace(instance.IconURL)
		candidate.CreatedAt = now
		candidate.UpdatedAt = now
		var existingRow record.ProviderInstance
		hadExisting := false
		existing, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		switch translated := db.Translate(err); {
		case err == nil:
			if existing.TypeKey != instance.TypeKey {
				return fmt.Errorf("provider %q has type %q: %w", identifier, existing.TypeKey, apierrors.ErrAlreadyExists)
			}
			hadExisting = true
			existingRow = existing
			candidate.IsUIReadonly = existing.IsUIReadonly
			candidate.IsUIHidden = existing.IsUIHidden
			candidate.CreatedAt = existing.CreatedAt
		case !stdErrors.Is(translated, apierrors.ErrNotFound):
			return translated
		}
		newRow := providerRecordFromModel(&candidate)
		discoveryChanged = hadExisting && discoveryConfigChanged(existingRow, newRow)
		rows := []record.ProviderInstance{newRow}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider restore fails", "provider_id", identifier, "error", err)
		}
		return err
	}
	if s.logger != nil {
		s.logger.Info("Provider restored", "provider_id", identifier, "type", instance.TypeKey)
	}
	s.notifyChanged(Change{ProviderID: identifier, DiscoveryChanged: discoveryChanged})
	return nil
}

// Get returns a provider instance by identifier. A miss reports the
// not-found sentinel with provider context.
func (s *GormService) Get(ctx context.Context, identifier string) (*models.ProviderInstance, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(identifier)
	row, err := query.First[record.ProviderInstance](ctx, s.database.Handle, clause.Eq{Column: "id", Value: trimmed})
	if err != nil {
		translated := db.Translate(err)
		if stdErrors.Is(translated, apierrors.ErrNotFound) {
			if s.logger != nil {
				s.logger.Debug("Provider lookup missed", "provider_id", trimmed)
			}
			return nil, apierrors.NewNotFoundError("provider", identifier)
		}
		if s.logger != nil {
			s.logger.Debug("Provider lookup fails", "provider_id", trimmed, "error", err)
		}
		return nil, translated
	}
	if s.logger != nil {
		s.logger.Debug("Provider fetched", "provider_id", row.ID, "type", row.TypeKey)
	}
	return providerModelFromRecord(row), nil
}

// List returns all provider instances sorted by identifier.
func (s *GormService) List(ctx context.Context) ([]*models.ProviderInstance, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.ProviderInstance](ctx, s.database.Handle, orderProvidersByIdentifier())
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider list fails", "error", err)
		}
		return nil, db.Translate(err)
	}
	items := make([]*models.ProviderInstance, 0, len(rows))
	for _, row := range rows {
		items = append(items, providerModelFromRecord(row))
	}
	if s.logger != nil {
		s.logger.Debug("Providers listed", "count", len(items))
	}
	return items, nil
}

// AnyEnabled reports whether any enabled provider serves one of the type
// keys.
func (s *GormService) AnyEnabled(ctx context.Context, typeKeys []string) (bool, error) {
	if _, err := s.requireHandle(); err != nil {
		return false, err
	}
	values := make([]any, 0, len(typeKeys))
	for _, typeKey := range typeKeys {
		values = append(values, typeKey)
	}
	count, err := query.Count[record.ProviderInstance](ctx, s.database.Handle, clause.IN{Column: "type_key", Values: values}, clause.Eq{Column: "disabled", Value: false})
	if err != nil {
		return false, db.Translate(err)
	}
	return count > 0, nil
}

// GetByType returns all providers served by a type key, sorted by identifier.
func (s *GormService) GetByType(ctx context.Context, typeKey string) ([]*models.ProviderInstance, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.ProviderInstance](ctx, s.database.Handle, clause.Eq{Column: "type_key", Value: typeKey}, orderProvidersByIdentifier())
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider list by type fails", "type", typeKey, "error", err)
		}
		return nil, db.Translate(err)
	}
	items := make([]*models.ProviderInstance, 0, len(rows))
	for _, row := range rows {
		items = append(items, providerModelFromRecord(row))
	}
	if s.logger != nil {
		s.logger.Debug("Providers listed by type", "type", typeKey, "count", len(items))
	}
	return items, nil
}

// GetByTypeAndQualifier returns a specific provider by type and qualifier.
// The qualifier runs through the same slugify as identifier generation, so
// lookups use the stored form. Dedup-suffixed duplicates resolve only by
// exact identifier via Get.
func (s *GormService) GetByTypeAndQualifier(ctx context.Context, typeKey, qualifier string) (*models.ProviderInstance, error) {
	identifier := typeKey
	if qualifier != "" {
		identifier = typeKey + ":" + util.SlugifyOrDefault(qualifier, "provider")
	}
	return s.Get(ctx, identifier)
}

// Update replaces a provider mutable fields. Custom rows normalize base_url
// when a configuration reads present. The disabled toggle sets the admin
// cause on disable and clears it on re-enable. One transaction holds the
// read-modify-write on the transaction handle only.
func (s *GormService) Update(ctx context.Context, identifier string, options UpdateOptions) (*models.ProviderInstance, error) {
	name := strings.TrimSpace(options.Name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(name) > 100 {
		return nil, fmt.Errorf("name must be 100 characters or less")
	}
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(identifier)
	var result *models.ProviderInstance
	wasEnabled := false
	discoveryChanged := false
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		beforeRow := row
		wasEnabled = !row.Disabled
		configuration := options.Config
		if row.TypeKey == TypeCustom && configuration != nil {
			normalized, err := models.NormalizeBaseURL(configBaseURL(configuration))
			if err != nil {
				return err
			}
			configuration = cloneProviderConfig(configuration)
			configuration[providerConfigBaseURLKey] = normalized
		}
		row.Name = name
		if configuration != nil {
			if err := s.validateProviderProxyConfig(row.TypeKey, configuration); err != nil {
				return err
			}
			baseURL, proxy, disableFailed, settings := splitProviderConfig(configuration)
			row.BaseURL = baseURL
			if proxy.Pool != "" {
				poolCopy := proxy.Pool
				row.ProxyPoolID = &poolCopy
			} else {
				row.ProxyPoolID = nil
			}
			row.ProxyCountries = proxy.Countries
			row.ProxyFallback = proxy.Fallback
			row.ProxyStickyTTLSeconds = proxy.StickyTTLSeconds
			row.DisableFailedCredentials = disableFailed
			// Plugin settings change only through SaveSettings: a form that
			// loaded before the last save holds old ones.
			delete(settings, pluginSettingsKey)
			if stored, ok := beforeRow.Settings[pluginSettingsKey]; ok {
				settings[pluginSettingsKey] = stored
			}
			row.Settings = settings
		}
		if options.Disabled != nil {
			if *options.Disabled {
				now := util.Now()
				row.Disabled = true
				row.DisabledBy = models.DisabledByAdmin
				row.DisabledReason = "disabled by admin"
				row.DisabledAt = &now
			} else {
				row.Disabled = false
				row.DisabledBy = ""
				row.DisabledReason = ""
				row.DisabledAt = nil
			}
		}
		row.IconURL = strings.TrimSpace(options.IconURL)
		row.UpdatedAt = util.Now()
		discoveryChanged = discoveryConfigChanged(beforeRow, row)
		rows := []record.ProviderInstance{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		result = providerModelFromRecord(row)
		return nil
	}); err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider update fails", "provider_id", trimmed, "error", err)
		}
		return nil, err
	}
	if s.logger != nil {
		s.logger.Info("Provider updated", "provider_id", trimmed, "type", result.TypeKey, "disabled", result.Disabled, "disabled_by", result.DisabledBy)
	}
	s.notifyChanged(Change{ProviderID: trimmed, DiscoveryChanged: discoveryChanged})
	if options.Disabled != nil && *options.Disabled && wasEnabled {
		s.notifyProviderDisabled(result)
	}
	if options.Disabled != nil && !*options.Disabled && !wasEnabled && s.luaService != nil {
		s.luaService.NotifyProviderEnabled(result)
	}
	return result, nil
}

func (s *GormService) validateProviderProxyConfig(typeKey string, configuration map[string]any) error {
	proxyConfig, err := models.ParseProviderProxyConfig(configuration)
	if err != nil {
		return fmt.Errorf("%s: %w", err.Error(), apierrors.ErrInvalidInput)
	}
	if models.IsAutoProxyPool(proxyConfig.Pool) && !s.ProxyHints(typeKey).AutoPoolAllowed() {
		return apierrors.ErrAutoProxyPoolRejected
	}
	return nil
}

// DeleteByTypes removes every provider of the given types while keeping
// their credentials as orphans. The plugin service calls it when a plugin
// stops serving types: on plugin delete and on an update that drops a type.
// It stops at the first failure.
func (s *GormService) DeleteByTypes(ctx context.Context, typeKeys []string) error {
	for _, typeKey := range typeKeys {
		instances, err := s.GetByType(ctx, typeKey)
		if err != nil {
			return err
		}
		for _, instance := range instances {
			if err := s.deleteProvider(ctx, instance.ID, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteWithoutBackend removes providers whose type has no Go adapter and
// no installed plugin row, and returns their identifiers. A disabled
// plugin still owns its types. Startup runs it once all Go adapters are
// registered, so rows left by removed plugins or by an import never route.
func (s *GormService) DeleteWithoutBackend(ctx context.Context) ([]string, error) {
	if s.luaService == nil {
		return nil, fmt.Errorf("provider plugin service is not configured: %w", apierrors.ErrInvalidInput)
	}
	plugins, err := s.luaService.ListSQLite(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plugins: %w", err)
	}
	pluginTypes := map[string]bool{}
	for _, plugin := range plugins {
		for _, typeKey := range plugin.TypeKeys() {
			pluginTypes[typeKey] = true
		}
	}
	instances, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	deleted := []string{}
	for _, instance := range instances {
		if pluginTypes[instance.TypeKey] {
			continue
		}
		if _, ok := s.GoAdapterFor(instance.TypeKey); ok {
			continue
		}
		if err := s.Delete(ctx, instance.ID); err != nil {
			return deleted, err
		}
		deleted = append(deleted, instance.ID)
	}
	return deleted, nil
}

// Delete removes a provider and its credentials. Model override, managed
// virtual model, virtual member and token allow-list rows cascade from the
// foreign keys; credentials and cached rows clear explicitly. A zero-row
// delete reports the not-found sentinel.
//
// A provider a network peer still offers keeps its row: a local row loses
// its keys and configuration and turns network-backed, so the rules that
// reference it stay. A network-backed row a peer offers cannot be deleted.
func (s *GormService) Delete(ctx context.Context, identifier string) error {
	return s.deleteProvider(ctx, identifier, false)
}

func (s *GormService) deleteProvider(ctx context.Context, identifier string, keepCredentials bool) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(identifier)
	offered := s.offeredByNetwork(trimmed)
	// on_delete hooks see every credential while it still exists: the
	// plugin removes the accounts it made for them. Skip when keeping
	// credentials as orphans on plugin removal.
	if !keepCredentials && s.luaService != nil {
		if instance, err := s.Get(ctx, trimmed); err == nil {
			s.luaService.RunDeleteHooks(ctx, instance)
		}
	}
	released := false
	var deletedSnapshot *models.ProviderInstance
	var credentialIDs []string
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows, err := query.Find[record.Credential](ctx, transaction, clause.Eq{Column: "provider_id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		for _, row := range rows {
			credentialIDs = append(credentialIDs, row.ID)
		}
		row, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		if offered && row.TypeKey == TypeNetwork {
			return fmt.Errorf("provider %q: %w", trimmed, apierrors.ErrProviderOfferedByNetwork)
		}
		if !row.Disabled {
			deletedSnapshot = providerModelFromRecord(row)
		}
		if offered && row.TypeKey != TypeVirtual {
			released = true
			return releaseInTransaction(ctx, transaction, row)
		}
		if !keepCredentials {
			if _, err := query.Delete[record.Credential](ctx, transaction, clause.Eq{Column: "provider_id", Value: trimmed}); err != nil {
				return db.Translate(err)
			}
		}
		affected, err := query.Delete[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return fmt.Errorf("provider %q: %w", trimmed, apierrors.ErrNotFound)
		}
		return nil
	}); err != nil {
		if s.logger != nil {
			s.logger.Debug("Provider delete fails", "provider_id", trimmed, "error", err)
		}
		return err
	}
	if keepCredentials {
		credentialIDs = nil
	}
	s.clearProviderCache(ctx, trimmed, credentialIDs)
	if s.logger != nil {
		s.logger.Info("Provider cache cleanup succeeded", "provider_id", trimmed, "count", len(credentialIDs))
	}
	if s.logger != nil {
		if released {
			s.logger.Info("Provider released to network", "provider_id", trimmed)
		} else {
			s.logger.Info("Provider deleted", "provider_id", trimmed)
		}
	}
	s.notifyChanged(Change{ProviderID: trimmed, DiscoveryChanged: true, Deleted: true})
	if deletedSnapshot != nil {
		s.notifyProviderDisabled(deletedSnapshot)
	}
	return nil
}

// clearProviderCache removes cached health and model info rows of a
// deleted provider. The durable delete already succeeded, so failures log
// and continue: orphaned cache rows never match a provider lookup and the
// next delete or prune pass converges them.
func (s *GormService) clearProviderCache(ctx context.Context, providerID string, credentialIDs []string) {
	if len(credentialIDs) > 0 {
		values := make([]any, 0, len(credentialIDs))
		for _, identifier := range credentialIDs {
			values = append(values, identifier)
		}
		condition := clause.IN{Column: "credential_id", Values: values}
		if _, err := query.Delete[record.CredentialHealth](ctx, s.database.Cache, condition); err != nil && s.logger != nil {
			s.logger.Warn("Provider cache health cleanup fails", "provider_id", providerID, "err", err)
		}
	}
	provider := clause.Eq{Column: "provider_id", Value: providerID}
	if _, err := query.Delete[record.ModelInfoCapability](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model capability cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelInfoModality](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model modality cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelInfoEndpoint](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model endpoint cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelInfo](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelInfoSnapshot](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model snapshot cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelImport](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model import cleanup fails", "provider_id", providerID, "err", err)
	}
	if _, err := query.Delete[record.ModelRecheck](ctx, s.database.Cache, provider); err != nil && s.logger != nil {
		s.logger.Warn("Provider cache model recheck cleanup fails", "provider_id", providerID, "err", err)
	}
	if s.logger != nil {
		s.logger.Debug("Provider cache cleared", "provider_id", providerID, "count", len(credentialIDs))
	}
}

// uniqueProviderIDInTransaction generates the next free provider identifier
// on the transaction handle. The scheme mirrors the previous uniqueID: the
// qualifier slug when present, the custom name slug for custom rows, else
// the bare type key, with a numeric suffix on collision.
func (s *GormService) uniqueProviderIDInTransaction(ctx context.Context, transaction *gorm.DB, typeKey, qualifier, name string) (string, error) {
	base := baseProviderID(typeKey, qualifier, name)
	identifier := base
	for counter := 2; ; counter++ {
		_, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			if stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
				return identifier, nil
			}
			return "", db.Translate(err)
		}
		identifier = fmt.Sprintf("%s-%d", base, counter)
		if s != nil && s.logger != nil {
			s.logger.Debug("Provider identifier deduped", "provider_id", identifier, "type", typeKey, "count", counter)
		}
	}
}

// baseProviderID is the identifier a new provider takes before a numeric
// suffix: the qualifier slug when present, the custom name slug for custom
// rows, else the bare type key.
func baseProviderID(typeKey, qualifier, name string) string {
	switch {
	case qualifier != "":
		return typeKey + ":" + util.SlugifyOrDefault(qualifier, "provider")
	case typeKey == TypeCustom:
		return "custom:" + util.SlugifyOrDefault(name, "provider")
	default:
		return typeKey
	}
}

// cloneProviderConfig copies a configuration map so normalization never
// mutates the caller map. A missing map reads as an empty map.
func cloneProviderConfig(configuration map[string]any) map[string]any {
	cloned := make(map[string]any, len(configuration))
	for key, value := range configuration {
		cloned[key] = value
	}
	return cloned
}
