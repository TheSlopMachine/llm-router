package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// pluginSettingsKey is the provider config key that holds plugin settings.
const pluginSettingsKey = "settings"

// Directory is the provider directory the plugin runtime reads and writes.
type Directory struct {
	service *GormService
}

// Directory returns the plugin runtime view of the provider service.
func (s *GormService) Directory() *Directory {
	return &Directory{service: s}
}

// Get returns one provider.
func (directory *Directory) Get(ctx context.Context, providerID string) (*models.ProviderInstance, error) {
	return directory.service.Get(ctx, providerID)
}

// ListByType returns the providers of one type.
func (directory *Directory) ListByType(ctx context.Context, typeKey string) ([]*models.ProviderInstance, error) {
	return directory.service.GetByType(ctx, typeKey)
}

// SaveSettings replaces the plugin settings of a provider. Secret values
// arrive sealed.
func (directory *Directory) SaveSettings(ctx context.Context, providerID string, settings map[string]any) error {
	copied := make(map[string]any, len(settings))
	for key, value := range settings {
		copied[key] = value
	}
	discoveryChanged := false
	err := directory.service.updateRow(ctx, providerID, func(row *record.ProviderInstance) {
		before := *row
		next := make(map[string]any, len(row.Settings)+1)
		for key, value := range row.Settings {
			next[key] = value
		}
		next[pluginSettingsKey] = copied
		row.Settings = next
		discoveryChanged = discoveryConfigChanged(before, *row)
	})
	if err != nil {
		return err
	}
	directory.service.notifyChanged(Change{ProviderID: providerID, DiscoveryChanged: discoveryChanged})
	return nil
}

// SetStatus stores the plugin status line of a provider. A nil status
// clears it.
func (directory *Directory) SetStatus(ctx context.Context, providerID string, status *luaplugin.Status) error {
	encoded := ""
	if status != nil {
		raw, err := json.Marshal(status)
		if err != nil {
			return fmt.Errorf("encode provider status: %w", err)
		}
		encoded = string(raw)
	}
	return directory.service.updateRow(ctx, providerID, func(row *record.ProviderInstance) {
		row.StatusJSON = encoded
	})
}

// SetMigrating marks a provider whose data migrations run or failed.
func (directory *Directory) SetMigrating(ctx context.Context, providerID string, migrating bool, failure string) error {
	return directory.service.updateRow(ctx, providerID, func(row *record.ProviderInstance) {
		row.Migrating = migrating
		row.MigrationFailure = failure
	})
}

// SetMigratedVersion records the last data migration step a provider
// passed.
func (directory *Directory) SetMigratedVersion(ctx context.Context, providerID, version string) error {
	return directory.service.updateRow(ctx, providerID, func(row *record.ProviderInstance) {
		row.MigratedVersion = version
	})
}

// updateRow reads, changes and writes one provider row in one transaction.
func (s *GormService) updateRow(ctx context.Context, providerID string, change func(row *record.ProviderInstance)) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(providerID)
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		change(&row)
		row.UpdatedAt = util.Now()
		rows := []record.ProviderInstance{row}
		return db.Translate(query.CreateInBatches(ctx, transaction, &rows, 1, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}))
	})
}
