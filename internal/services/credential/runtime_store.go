package credential

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// RuntimeStore is the credential storage of the plugin runtime. It stores
// data as given: validation and hooks run in the runtime.
type RuntimeStore struct {
	service *GormService
}

// RuntimeStore returns the storage the plugin runtime uses.
func (s *GormService) RuntimeStore() *RuntimeStore {
	return &RuntimeStore{service: s}
}

var _ luaplugin.CredentialStore = (*RuntimeStore)(nil)

// List returns every credential of a provider.
func (store *RuntimeStore) List(ctx context.Context, providerID string) ([]*models.Credential, error) {
	return store.service.ListByProvider(ctx, providerID)
}

// Get returns one credential.
func (store *RuntimeStore) Get(ctx context.Context, id string) (*models.Credential, error) {
	return store.service.Get(ctx, id)
}

// Create stores a new credential with the billing kind its plugin declares.
func (store *RuntimeStore) Create(ctx context.Context, providerID, label string, data map[string]any, expiresAt *time.Time) (*models.Credential, error) {
	return store.service.CreateRaw(ctx, providerID, label, data, expiresAt, "")
}

// UpdateData replaces the data and expiry of a credential.
func (store *RuntimeStore) UpdateData(ctx context.Context, id string, data map[string]any, expiresAt *time.Time) error {
	return store.service.Update(ctx, id, data, expiresAt)
}

// UpdateLabel renames a credential.
func (store *RuntimeStore) UpdateLabel(ctx context.Context, id, label string) error {
	return store.service.updateColumn(ctx, id, "label", label, func(row record.Credential) string { return row.Label })
}

// DisableByPlugin disables a credential for a plugin verdict.
func (store *RuntimeStore) DisableByPlugin(ctx context.Context, id, reason string) error {
	return store.service.DisableByPlugin(ctx, id, reason)
}

// EnableByPlugin ends a disable the plugin caused.
func (store *RuntimeStore) EnableByPlugin(ctx context.Context, id string) error {
	return store.service.EnableByPlugin(ctx, id)
}

// SetStatus stores or clears the status line of a credential.
func (store *RuntimeStore) SetStatus(ctx context.Context, id string, status *luaplugin.Status) error {
	encoded := ""
	if status != nil {
		raw, err := json.Marshal(status)
		if err != nil {
			return fmt.Errorf("encode credential status: %w", err)
		}
		encoded = string(raw)
	}
	return store.service.updateColumn(ctx, id, "status_json", encoded, func(row record.Credential) string { return row.StatusJSON })
}

// Status reads the status line of a credential, or nil.
func (store *RuntimeStore) Status(ctx context.Context, id string) (*luaplugin.Status, error) {
	credential, err := store.service.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return DecodeStatus(credential.StatusJSON)
}

// DecodeStatus reads a stored status line, or nil when there is none.
func DecodeStatus(encoded string) (*luaplugin.Status, error) {
	if encoded == "" {
		return nil, nil
	}
	var status luaplugin.Status
	if err := json.Unmarshal([]byte(encoded), &status); err != nil {
		return nil, fmt.Errorf("decode status: %w", err)
	}
	return &status, nil
}

// SetBilling sets the billing kind of a credential.
func (store *RuntimeStore) SetBilling(ctx context.Context, id, kind string) error {
	return store.service.updateColumn(ctx, id, "billing", kind, func(row record.Credential) string { return row.Billing })
}

// SetMigratedVersion records the last migration step a credential passed.
func (store *RuntimeStore) SetMigratedVersion(ctx context.Context, id, version string) error {
	return store.service.updateColumn(ctx, id, "migrated_version", version, func(row record.Credential) string { return row.MigratedVersion })
}

// updateColumn writes one column of a credential in one transaction. A
// value that is stored already writes and publishes nothing.
func (s *GormService) updateColumn(ctx context.Context, id, column, value string, stored func(row record.Credential) string) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	changedProvider := ""
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.Credential](ctx, transaction, clause.Eq{Column: "id", Value: id})
		if err != nil {
			return fmt.Errorf("credential %q: %w", id, db.Translate(err))
		}
		if stored(row) == value {
			return nil
		}
		if _, err := query.Update[record.Credential](ctx, transaction, column, value, clause.Eq{Column: "id", Value: id}); err != nil {
			return db.Translate(err)
		}
		changedProvider = row.ProviderID
		_, err = query.Update[record.Credential](ctx, transaction, "updated_at", util.Now(), clause.Eq{Column: "id", Value: id})
		return db.Translate(err)
	}); err != nil {
		return err
	}
	if changedProvider != "" {
		s.publishChange(ctx, changedProvider)
	}
	return nil
}
