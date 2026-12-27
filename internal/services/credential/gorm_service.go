package credential

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	stdErrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// GormService manages credentials on the SQLite handles with explicit
// converters between wire types and credential rows. Credential rows live in
// the durable database; health verdicts live in the cache file and reference
// credentials softly. Every statement runs through
// internal/db/query with typed clauses.
type GormService struct {
	database        *db.Database
	providerService *provider.GormService
	logger          *slog.Logger
	onDeleted       func(credentialIDs []string)
}

// SetOnDeleted registers a callback fired after credentials are deleted here.
// Credentials that go with their provider report through the provider.
func (s *GormService) SetOnDeleted(function func(credentialIDs []string)) { s.onDeleted = function }

// NewGorm constructs a GORM-backed credential service on the SQLite handle.
// providerService serves backend validation through provider.Resolve; it
// must read non-nil. When the provider service carries the plugin runtime,
// the runtime gets this service as its credential store. Construction
// performs no I/O.
func NewGorm(database *db.Database, providerService *provider.GormService) *GormService {
	service := &GormService{database: database, providerService: providerService}
	if providerService != nil && providerService.LuaService() != nil {
		runtime := providerService.LuaService()
		runtime.SetCredentialStore(service.RuntimeStore())
		runtime.SetCredentialRemover(service.Delete)
	}
	return service
}

// publishChange tells the open plugin views of a provider that one of its
// credentials changed. Every write here ends with it.
func (s *GormService) publishChange(ctx context.Context, providerID string) {
	if s.providerService == nil {
		return
	}
	if luaService := s.providerService.LuaService(); luaService != nil {
		luaService.Publish(ctx, providerID, luaplugin.TopicCredentials)
	}
}

// converter turns rows into models and marks the credentials whose provider
// renews lapsed tokens. It looks each provider up once per call. A provider
// it cannot read counts as not renewing, so its lapsed keys stay hidden.
func (s *GormService) converter(ctx context.Context) func(record.Credential) *models.Credential {
	renewable := map[string]bool{}
	return func(row record.Credential) *models.Credential {
		credential := credentialModelFromRecord(row)
		known, ok := renewable[row.ProviderID]
		if !ok {
			known = s.renewable(ctx, row.ProviderID)
			renewable[row.ProviderID] = known
		}
		credential.Renewable = known
		return credential
	}
}

func (s *GormService) renewable(ctx context.Context, providerID string) bool {
	if s.providerService == nil {
		return false
	}
	instance, err := s.providerService.Get(ctx, providerID)
	if err != nil {
		s.log().Debug("Provider lookup for credential renewal fails", "provider_id", providerID, "error", err)
		return false
	}
	return s.providerService.CredentialsRenewable(instance.TypeKey)
}

// SetLogger wires structured logging.
func (s *GormService) SetLogger(l *slog.Logger) { s.logger = l }

func (s *GormService) log() *slog.Logger {
	if s == nil || s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

// AddOptions holds parameters for adding a new credential to a provider's pool.
type AddOptions struct {
	ProviderID string
	Label      string
	Data       map[string]any
}

// orderCredentialsByIdentifier sorts credential rows by primary key.
func orderCredentialsByIdentifier() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "id"}}}}
}

// requireHandle fails closed when either SQLite handle is missing.
func (s *GormService) requireHandle() (*db.Database, error) {
	if s == nil || s.database == nil || s.database.Handle == nil || s.database.Cache == nil {
		return nil, fmt.Errorf("credential sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.database, nil
}

// requireProviderService fails closed when backend validation is unwired.
func (s *GormService) requireProviderService() (*provider.GormService, error) {
	if s == nil || s.providerService == nil {
		return nil, fmt.Errorf("credential provider service is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.providerService, nil
}

// validateCredentialData dispatches credential validation to the Go adapter
// or the Lua validate_credentials handler for the provider type key. Runs
// outside transactions: Lua and adapter calls never run on a transaction
// handle.
func (s *GormService) validateCredentialData(ctx context.Context, providerService *provider.GormService, providerID string, data map[string]any) (map[string]any, error) {
	resolved, err := provider.Resolve(providerService, ctx, providerID)
	if err != nil {
		return nil, err
	}
	if resolved.IsLua() {
		luaService := providerService.LuaService()
		if luaService == nil {
			return nil, fmt.Errorf("no backend for provider type %q: plugin service not wired", resolved.Instance.TypeKey)
		}
		validated, validateError := luaService.ValidateCredentialData(ctx, resolved.Instance, data)
		if validateError != nil {
			return nil, fmt.Errorf("invalid credentials: %w", validateError)
		}
		return validated, nil
	}
	if err := resolved.Go.ValidateCredentials(data); err != nil {
		return nil, fmt.Errorf("invalid credentials: %w", err)
	}
	return data, nil
}

// pluginInstance returns the provider instance when a plugin serves it.
func (s *GormService) pluginInstance(ctx context.Context, providerService *provider.GormService, providerID string) (*models.ProviderInstance, *luaplugin.Service, error) {
	resolved, err := provider.Resolve(providerService, ctx, providerID)
	if err != nil {
		return nil, nil, err
	}
	if !resolved.IsLua() || providerService.LuaService() == nil {
		return nil, nil, nil
	}
	return resolved.Instance, providerService.LuaService(), nil
}

// Add validates and persists a new credential for the given provider.
// Validation runs outside the transaction; the insert runs in one
// transaction on the transaction handle only. The provider row must exist:
// a dangling provider fails through the foreign key as invalid input.
func (s *GormService) Add(ctx context.Context, options AddOptions) (*models.Credential, error) {
	providerService, err := s.requireProviderService()
	if err != nil {
		return nil, err
	}
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	data := options.Data
	if data == nil {
		data = map[string]any{}
	}
	instance, luaService, err := s.pluginInstance(ctx, providerService, options.ProviderID)
	if err != nil {
		return nil, err
	}
	if luaService != nil {
		return luaService.CreateCredential(ctx, instance, options.Label, data)
	}
	validated, err := s.validateCredentialData(ctx, providerService, options.ProviderID, data)
	if err != nil {
		s.log().Debug("Credential validation rejects input", "provider_id", options.ProviderID, "error", err)
		return nil, err
	}
	return s.CreateRaw(ctx, options.ProviderID, options.Label, validated, nil, "")
}

// CreateRaw stores a credential as given, without validation or hooks.
// The plugin runtime calls it after it validated the data.
func (s *GormService) CreateRaw(ctx context.Context, providerID, label string, data map[string]any, expiresAt *time.Time, billing string) (*models.Credential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	options := AddOptions{ProviderID: providerID, Label: label, Data: data}
	identifier, err := util.GenerateID()
	if err != nil {
		s.log().Debug("Credential creation fails", "provider_id", options.ProviderID, "operation", "generate_id", "error", err)
		return nil, err
	}
	now := util.Now()
	credential := &models.Credential{
		ID:         identifier,
		ProviderID: options.ProviderID,
		Label:      options.Label,
		Data:       data,
		ExpiresAt:  expiresAt,
		Billing:    billing,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	row := credentialRecordFromModel(credential)
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if err := query.Create(ctx, transaction, &row); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		s.log().Debug("Credential creation fails", "provider_id", options.ProviderID, "operation", "create", "error", err)
		return nil, err
	}
	s.log().Info("Credential creation succeeds", "credential_id", identifier, "provider_id", options.ProviderID)
	s.publishChange(ctx, options.ProviderID)
	return s.converter(ctx)(row), nil
}

// Restore writes a backup credential under its own identifier: a new row, or
// the stored row with the backup's label, data, expiry, disabled state and
// order. Usage counters of a stored row stay. The data passes the provider's
// credential validation first. A stored row of another provider fails with
// the already-exists sentinel.
func (s *GormService) Restore(ctx context.Context, credential *models.Credential) error {
	providerService, err := s.requireProviderService()
	if err != nil {
		return err
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	if credential == nil || credential.ID == "" || credential.ProviderID == "" {
		return fmt.Errorf("credential identifier and provider are required: %w", apierrors.ErrInvalidInput)
	}
	data := credential.Data
	if data == nil {
		data = map[string]any{}
	}
	validated, err := s.validateCredentialData(ctx, providerService, credential.ProviderID, data)
	if err != nil {
		if !stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential validation rejects input", "credential_id", credential.ID, "provider_id", credential.ProviderID, "error", err)
			return err
		}
	} else {
		data = validated
	}
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		now := util.Now()
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: credential.ID})
		switch translated := db.Translate(err); {
		case err == nil:
			if row.ProviderID != credential.ProviderID {
				return fmt.Errorf("credential %q belongs to provider %q: %w", credential.ID, row.ProviderID, apierrors.ErrAlreadyExists)
			}
		case stdErrors.Is(translated, apierrors.ErrNotFound):
			row = record.Credential{ID: credential.ID, ProviderID: credential.ProviderID, CreatedAt: now}
		default:
			return translated
		}
		row.Label = credential.Label
		row.Data = data
		row.ExpiresAt = normalizeCredentialTime(credential.ExpiresAt)
		row.Disabled = credential.Disabled
		row.DisabledBy = credential.DisabledBy
		row.DisabledReason = credential.DisabledReason
		row.DisabledAt = normalizeCredentialTime(credential.DisabledAt)
		row.SortOrder = credential.Order
		row.UpdatedAt = now
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		s.log().Debug("Credential restore fails", "credential_id", credential.ID, "provider_id", credential.ProviderID, "error", err)
		return err
	}
	s.log().Info("Credential restore succeeds", "credential_id", credential.ID, "provider_id", credential.ProviderID)
	s.publishChange(ctx, credential.ProviderID)
	return nil
}

// Get returns a single credential by identifier. A miss reports the
// not-found sentinel with credential context.
func (s *GormService) Get(ctx context.Context, identifier string) (*models.Credential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	row, err := query.First[record.Credential](ctx, s.database.Handle, clause.Eq{Column: "id", Value: identifier})
	if err != nil {
		translated := db.Translate(err)
		if stdErrors.Is(translated, apierrors.ErrNotFound) {
			s.log().Debug("Credential lookup misses", "credential_id", identifier)
			return nil, apierrors.NewNotFoundError("credential", identifier)
		}
		s.log().Debug("Credential lookup fails", "credential_id", identifier, "operation", "get", "error", translated)
		return nil, translated
	}
	credential := s.converter(ctx)(row)
	s.log().Debug("Credential lookup succeeds", "credential_id", identifier, "provider_id", credential.ProviderID)
	return credential, nil
}

// ListUsable returns routable credentials for a provider: non-expired and
// not disabled, ordered by identifier. Empty pools yield an empty slice,
// never an error. Selection among them belongs to the plugin.
func (s *GormService) ListUsable(ctx context.Context, providerID string) ([]*models.Credential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.Credential](ctx, s.database.Handle, clause.Eq{Column: "provider_id", Value: providerID}, orderCredentialsByIdentifier())
	if err != nil {
		translated := db.Translate(err)
		s.log().Debug("Credential listing fails", "provider_id", providerID, "operation", "list_usable", "error", translated)
		return nil, translated
	}
	available := make([]*models.Credential, 0, len(rows))
	expired := 0
	disabled := 0
	convert := s.converter(ctx)
	for _, row := range rows {
		credential := convert(row)
		if credential.IsExpired() {
			expired++
			continue
		}
		if credential.Disabled {
			disabled++
			continue
		}
		available = append(available, credential)
	}
	s.log().Debug("Credential listing succeeds", "provider_id", providerID, "count", len(available), "total", len(rows), "expired", expired, "disabled", disabled)
	return available, nil
}

// All returns routable credentials for a provider, denying empty pools:
// the router gate maps absence to NoCredential before plugins run.
func (s *GormService) All(ctx context.Context, providerID string) ([]*models.Credential, error) {
	available, err := s.ListUsable(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if len(available) == 0 {
		s.log().Debug("Credential pool empties", "provider_id", providerID)
		return nil, fmt.Errorf("no available credentials for provider %s: %w", providerID, apierrors.ErrNoCredential)
	}
	return available, nil
}

// ListByProvider returns all credentials for a provider ordered by
// identifier.
func (s *GormService) ListByProvider(ctx context.Context, providerID string) ([]*models.Credential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.Credential](ctx, s.database.Handle, clause.Eq{Column: "provider_id", Value: providerID}, orderCredentialsByIdentifier())
	if err != nil {
		translated := db.Translate(err)
		s.log().Debug("Credential listing fails", "provider_id", providerID, "operation", "list_by_provider", "error", translated)
		return nil, translated
	}
	items := make([]*models.Credential, 0, len(rows))
	convert := s.converter(ctx)
	for _, row := range rows {
		items = append(items, convert(row))
	}
	s.log().Debug("Credential listing succeeds", "provider_id", providerID, "count", len(items))
	return items, nil
}

// ListAll returns every credential belonging to an existing provider,
// ordered by identifier. Orphan credentials whose provider was removed
// are excluded; use ListOrphans to inspect them.
func (s *GormService) ListAll(ctx context.Context) ([]*models.Credential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	providers, err := query.Find[record.ProviderInstance](ctx, s.database.Handle)
	if err != nil {
		translated := db.Translate(err)
		s.log().Debug("Credential listing fails", "operation", "list_all", "error", translated)
		return nil, translated
	}
	activeProviders := make(map[string]bool, len(providers))
	for _, instance := range providers {
		activeProviders[instance.ID] = true
	}
	rows, err := query.Find[record.Credential](ctx, s.database.Handle, orderCredentialsByIdentifier())
	if err != nil {
		translated := db.Translate(err)
		s.log().Debug("Credential listing fails", "operation", "list_all", "error", translated)
		return nil, translated
	}
	items := make([]*models.Credential, 0, len(rows))
	convert := s.converter(ctx)
	for _, row := range rows {
		if !activeProviders[row.ProviderID] {
			continue
		}
		items = append(items, convert(row))
	}
	s.log().Debug("Credential listing succeeds", "count", len(items))
	return items, nil
}

// ListOrphans returns credentials whose provider instance no longer exists,
// ordered by provider identifier and creation time. Secret data is omitted.
func (s *GormService) ListOrphans(ctx context.Context) ([]models.OrphanCredential, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	providers, err := query.Find[record.ProviderInstance](ctx, s.database.Handle)
	if err != nil {
		return nil, db.Translate(err)
	}
	activeProviders := make(map[string]bool, len(providers))
	for _, instance := range providers {
		activeProviders[instance.ID] = true
	}
	rows, err := query.Find[record.Credential](ctx, s.database.Handle, clause.OrderBy{Columns: []clause.OrderByColumn{
		{Column: clause.Column{Name: "provider_id"}},
		{Column: clause.Column{Name: "created_at"}, Desc: true},
		{Column: clause.Column{Name: "id"}},
	}})
	if err != nil {
		return nil, db.Translate(err)
	}
	orphans := []models.OrphanCredential{}
	for _, row := range rows {
		if activeProviders[row.ProviderID] {
			continue
		}
		orphans = append(orphans, models.OrphanCredential{
			ID:           row.ID,
			ProviderID:   row.ProviderID,
			Label:        row.Label,
			CreatedAt:    row.CreatedAt,
			LastUsedAt:   row.LastUsedAt,
			RequestCount: row.RequestCount,
		})
	}
	return orphans, nil
}

// DeleteOrphan removes one orphaned credential. Fails with ErrNotFound when
// missing and ErrInvalidInput when its provider still exists.
func (s *GormService) DeleteOrphan(ctx context.Context, identifier string) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			translated := db.Translate(err)
			if stdErrors.Is(translated, apierrors.ErrNotFound) {
				return apierrors.NewNotFoundError("credential", identifier)
			}
			return translated
		}
		if _, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: row.ProviderID}); err == nil {
			return fmt.Errorf("credential %q belongs to active provider %q: %w", identifier, row.ProviderID, apierrors.ErrInvalidInput)
		} else if !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
			return db.Translate(err)
		}
		affected, err := query.Delete[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return apierrors.NewNotFoundError("credential", identifier)
		}
		return nil
	}); err != nil {
		return err
	}
	s.clearCachedCredentialRows(ctx, []string{identifier})
	s.log().Info("Orphan credential deletion succeeds", "credential_id", identifier)
	return nil
}

// Update replaces a credential mutable fields (data, expiry). One
// transaction holds the read-modify-write on the transaction handle only.
func (s *GormService) Update(ctx context.Context, identifier string, data map[string]any, expiresAt *time.Time) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	providerID := ""
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		providerID = row.ProviderID
		row.Data = data
		row.ExpiresAt = normalizeCredentialTime(expiresAt)
		row.UpdatedAt = util.Now()
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential update misses", "credential_id", identifier)
		} else {
			s.log().Debug("Credential update fails", "credential_id", identifier, "operation", "update", "error", err)
		}
		return err
	}
	s.log().Info("Credential update succeeds", "credential_id", identifier, "provider_id", providerID)
	s.publishChange(ctx, providerID)
	return nil
}

// UpdateDetails edits the admin-facing fields: label, enable/disable, and
// optionally the credential data (revalidated against the provider backend
// when replaced). Validation runs outside the transaction; one transaction
// holds the read-modify-write on the transaction handle only.
func (s *GormService) UpdateDetails(ctx context.Context, identifier string, label *string, disabled *bool, data map[string]any) error {
	providerService, err := s.requireProviderService()
	if err != nil {
		return err
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	if data != nil {
		current, err := s.Get(ctx, identifier)
		if err != nil {
			return err
		}
		instance, luaService, err := s.pluginInstance(ctx, providerService, current.ProviderID)
		if err != nil {
			return err
		}
		if luaService != nil {
			if err := luaService.UpdateCredentialData(ctx, instance, current, data); err != nil {
				return fmt.Errorf("invalid credentials: %w", err)
			}
			data = nil
		} else if data, err = s.validateCredentialData(ctx, providerService, current.ProviderID, data); err != nil {
			s.log().Debug("Credential validation rejects input", "credential_id", identifier, "provider_id", current.ProviderID, "error", err)
			return err
		}
	}
	txnProviderID := ""
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		txnProviderID = row.ProviderID
		if label != nil {
			row.Label = *label
		}
		if disabled != nil {
			row.Disabled = *disabled
			if *disabled {
				now := util.Now()
				row.DisabledBy = models.DisabledByAdmin
				row.DisabledReason = "disabled by admin"
				row.DisabledAt = &now
			} else {
				row.DisabledBy = ""
				row.DisabledReason = ""
				row.DisabledAt = nil
			}
		}
		if data != nil {
			row.Data = data
		}
		row.UpdatedAt = util.Now()
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential update misses", "credential_id", identifier)
		} else {
			s.log().Debug("Credential update fails", "credential_id", identifier, "operation", "update_details", "error", err)
		}
		return err
	}
	if disabled != nil {
		if *disabled {
			s.log().Info("Credential disables by admin", "credential_id", identifier, "provider_id", txnProviderID)
		} else {
			s.log().Info("Credential enables by admin", "credential_id", identifier, "provider_id", txnProviderID)
		}
	} else {
		s.log().Info("Credential update succeeds", "credential_id", identifier, "provider_id", txnProviderID)
	}
	s.publishChange(ctx, txnProviderID)
	return nil
}

// DisableUnhealthy disables a credential on an explicit unhealthy
// health-check verdict. First wins: an already-disabled credential keeps
// its original cause. One transaction holds the read-modify-write on the
// transaction handle only.
func (s *GormService) DisableUnhealthy(ctx context.Context, identifier, reason string) error {
	if reason == "" {
		reason = "health check reported unhealthy"
	}
	if len(reason) > 1024 {
		reason = reason[:1024] + "…[truncated]"
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	changedProvider := ""
	noop := false
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if row.Disabled {
			noop = true
			return nil
		}
		now := util.Now()
		row.Disabled = true
		row.DisabledBy = models.DisabledByHealthcheck
		row.DisabledReason = reason
		row.DisabledAt = &now
		row.UpdatedAt = now
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		changedProvider = row.ProviderID
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential disable misses", "credential_id", identifier, "operation", "disable_unhealthy")
		} else {
			s.log().Debug("Credential disable fails", "credential_id", identifier, "operation", "disable_unhealthy", "error", err)
		}
		return err
	}
	if changedProvider != "" {
		s.publishChange(ctx, changedProvider)
		s.log().Info("Credential disables by healthcheck", "credential_id", identifier, "reason", reason)
	} else if noop {
		s.log().Debug("Credential disable skips disabled credential", "credential_id", identifier, "operation", "disable_unhealthy")
	}
	return nil
}

// DisableByPlugin disables a credential on a plugin dead-key verdict.
// First wins: an already-disabled credential keeps its original cause, so
// plugin writes never override admin or healthcheck disables. One
// transaction holds the read-modify-write on the transaction handle only.
func (s *GormService) DisableByPlugin(ctx context.Context, identifier, reason string) error {
	if reason == "" {
		reason = "disabled by plugin"
	}
	if len(reason) > 1024 {
		reason = reason[:1024] + "…[truncated]"
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	changedProvider := ""
	noop := false
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if row.Disabled {
			noop = true
			return nil
		}
		now := util.Now()
		row.Disabled = true
		row.DisabledBy = models.DisabledByPlugin
		row.DisabledReason = reason
		row.DisabledAt = &now
		row.UpdatedAt = now
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		changedProvider = row.ProviderID
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential disable misses", "credential_id", identifier, "operation", "disable_by_plugin")
		} else {
			s.log().Debug("Credential disable fails", "credential_id", identifier, "operation", "disable_by_plugin", "error", err)
		}
		return err
	}
	if changedProvider != "" {
		s.publishChange(ctx, changedProvider)
		s.log().Info("Credential disables by plugin", "credential_id", identifier, "reason", reason)
	} else if noop {
		s.log().Debug("Credential disable skips disabled credential", "credential_id", identifier, "operation", "disable_by_plugin")
	}
	return nil
}

// EnableByPlugin clears a plugin-caused disable when the key proves
// healthy again. Disables owned by admin or healthcheck verdicts stay
// untouched. One transaction holds the read-modify-write on the transaction
// handle only.
func (s *GormService) EnableByPlugin(ctx context.Context, identifier string) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	changedProvider := ""
	noopReason := ""
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if !row.Disabled {
			noopReason = "already_enabled"
			return nil
		}
		if row.DisabledBy != models.DisabledByPlugin {
			noopReason = "foreign_disable"
			return nil
		}
		row.Disabled = false
		row.DisabledBy = ""
		row.DisabledReason = ""
		row.DisabledAt = nil
		row.UpdatedAt = util.Now()
		rows := []record.Credential{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		changedProvider = row.ProviderID
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential enable misses", "credential_id", identifier, "operation", "enable_by_plugin")
		} else {
			s.log().Debug("Credential enable fails", "credential_id", identifier, "operation", "enable_by_plugin", "error", err)
		}
		return err
	}
	if changedProvider != "" {
		s.publishChange(ctx, changedProvider)
		s.log().Info("Credential enables by plugin", "credential_id", identifier)
	} else {
		s.log().Debug("Credential enable skips clearing", "credential_id", identifier, "reason", noopReason)
	}
	return nil
}

// Delete removes a credential by identifier in one conditioned delete.
// Cached health rows reference the credential softly across files,
// so the delete clears them explicitly after the durable delete succeeds. A
// zero-row delete reports the not-found sentinel.
func (s *GormService) Delete(ctx context.Context, identifier string) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	existing, err := s.Get(ctx, identifier)
	if err != nil {
		return err
	}
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		affected, err := query.Delete[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return fmt.Errorf("credential %q: %w", identifier, apierrors.ErrNotFound)
		}
		return nil
	}); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			s.log().Debug("Credential deletion misses", "credential_id", identifier)
		} else {
			s.log().Debug("Credential deletion fails", "credential_id", identifier, "operation", "delete", "error", err)
		}
		return err
	}
	s.clearCachedCredentialRows(ctx, []string{identifier})
	s.log().Info("Credential deletion succeeds", "credential_id", identifier, "count", 1)
	s.publishChange(ctx, existing.ProviderID)
	if s.providerService != nil {
		if instance, luaService, err := s.pluginInstance(ctx, s.providerService, existing.ProviderID); err == nil && luaService != nil {
			if err := luaService.CredentialDeleted(ctx, instance, existing); err != nil {
				s.log().Error("Credential on_delete not queued", "credential_id", identifier, "error", err)
			}
		}
	}
	return nil
}

// DeleteByProvider removes every credential of one provider in one
// conditioned delete. Cached health rows clear explicitly after the
// durable delete succeeds. Returns the removed count.
func (s *GormService) DeleteByProvider(ctx context.Context, providerID string) (int, error) {
	if _, err := s.requireHandle(); err != nil {
		return 0, err
	}
	var removed int64
	var credentialIDs []string
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows, err := query.Find[record.Credential](ctx, transaction, clause.Eq{Column: "provider_id", Value: providerID})
		if err != nil {
			return db.Translate(err)
		}
		for _, row := range rows {
			credentialIDs = append(credentialIDs, row.ID)
		}
		affected, err := query.Delete[record.Credential](ctx, transaction, clause.Eq{Column: "provider_id", Value: providerID})
		if err != nil {
			return db.Translate(err)
		}
		removed = affected
		return nil
	}); err != nil {
		s.log().Debug("Credential provider deletion fails", "provider_id", providerID, "operation", "delete_by_provider", "error", err)
		return 0, err
	}
	s.clearCachedCredentialRows(ctx, credentialIDs)
	s.log().Info("Credential provider deletion succeeds", "provider_id", providerID, "count", removed)
	if removed > 0 {
		s.publishChange(ctx, providerID)
	}
	return int(removed), nil
}

// ClearHealthCache drops every cached credential health verdict.
func (s *GormService) ClearHealthCache(ctx context.Context) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	return s.database.Cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return db.Translate(transaction.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&record.CredentialHealth{}).Error)
	})
}

// clearCachedCredentialRows removes the cached health rows of the given
// credentials and reports the deletion to the owner of limits and blocks. The
// durable delete already succeeded, so failures log and continue: orphaned
// cache rows never match a credential lookup and the next delete or prune
// pass converges them.
func (s *GormService) clearCachedCredentialRows(ctx context.Context, credentialIDs []string) {
	if len(credentialIDs) == 0 {
		return
	}
	values := make([]any, 0, len(credentialIDs))
	for _, identifier := range credentialIDs {
		values = append(values, identifier)
	}
	condition := clause.IN{Column: "credential_id", Values: values}
	if _, err := query.Delete[record.CredentialHealth](ctx, s.database.Cache, condition); err != nil {
		s.log().Warn("Credential cache health cleanup fails", "count", len(credentialIDs), "error", err)
	}
	if s.onDeleted != nil {
		s.onDeleted(credentialIDs)
	}
}
