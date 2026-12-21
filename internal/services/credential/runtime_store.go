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
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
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

// Create stores a new credential.
func (store *RuntimeStore) Create(ctx context.Context, providerID, label string, data map[string]any, expiresAt *time.Time, billing string) (*models.Credential, error) {
	return store.service.CreateRaw(ctx, providerID, label, data, expiresAt, billing)
}

// UpdateData replaces the data and expiry of a credential.
func (store *RuntimeStore) UpdateData(ctx context.Context, id string, data map[string]any, expiresAt *time.Time) error {
	return store.service.Update(ctx, id, data, expiresAt)
}

// UpdateLabel renames a credential.
func (store *RuntimeStore) UpdateLabel(ctx context.Context, id, label string) error {
	return store.service.updateColumn(ctx, id, "label", label)
}

// DisableByPlugin disables a credential for a plugin verdict.
func (store *RuntimeStore) DisableByPlugin(ctx context.Context, id, reason string) error {
	return store.service.DisableByPlugin(ctx, id, reason)
}

// EnableByPlugin ends a disable the plugin caused.
func (store *RuntimeStore) EnableByPlugin(ctx context.Context, id string) error {
	return store.service.EnableByPlugin(ctx, id)
}

// Park hides a credential in one scope.
func (store *RuntimeStore) Park(ctx context.Context, id, scope string, ttl time.Duration, reason string) error {
	return store.service.Park(ctx, id, scope, ttl, reason)
}

// Unpark ends one scoped park.
func (store *RuntimeStore) Unpark(ctx context.Context, id, scope string) error {
	return store.service.Unpark(ctx, id, scope)
}

// Parks lists the live parks of a credential.
func (store *RuntimeStore) Parks(ctx context.Context, id string) ([]luaplugin.Park, error) {
	entries, err := store.service.Parks(ctx, id)
	if err != nil {
		return nil, err
	}
	parks := make([]luaplugin.Park, 0, len(entries))
	for _, entry := range entries {
		parks = append(parks, luaplugin.Park{Scope: entry.Scope, Reason: entry.Reason, Until: entry.Until})
	}
	return parks, nil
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
	return store.service.updateColumn(ctx, id, "status_json", encoded)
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

// Billing reads the billing kind of a credential.
func (store *RuntimeStore) Billing(ctx context.Context, id string) (string, error) {
	credential, err := store.service.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return credential.Billing, nil
}

// SetBilling sets the billing kind of a credential.
func (store *RuntimeStore) SetBilling(ctx context.Context, id, kind string) error {
	return store.service.updateColumn(ctx, id, "billing", kind)
}

// SetMigratedVersion records the last migration step a credential passed.
func (store *RuntimeStore) SetMigratedVersion(ctx context.Context, id, version string) error {
	return store.service.updateColumn(ctx, id, "migrated_version", version)
}

// updateColumn writes one column of a credential in one transaction.
func (s *GormService) updateColumn(ctx context.Context, id, column string, value any) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		affected, err := query.Update[record.Credential](ctx, transaction, column, value, clause.Eq{Column: "id", Value: id})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return fmt.Errorf("credential %q: %w", id, apierrors.ErrNotFound)
		}
		_, err = query.Update[record.Credential](ctx, transaction, "updated_at", util.Now(), clause.Eq{Column: "id", Value: id})
		return db.Translate(err)
	})
}
