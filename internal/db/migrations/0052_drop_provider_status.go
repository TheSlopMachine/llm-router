// Drop provider status owns migration version 34 of the durable database.
//
// Version 34 drops provider_instances.status_json in place with SQLite's
// ALTER TABLE DROP COLUMN (supported since 3.35.0, enforced by
// AssertOpenState) because GORM's DropColumn rebuilds the table and fires
// ON DELETE CASCADE across every child table referencing provider_instances.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type providerStatusSnapshot struct {
	ID         string `gorm:"primaryKey"`
	StatusJSON string `gorm:"column:status_json"`
}

// TableName pins the provider instances table name.
func (providerStatusSnapshot) TableName() string {
	return "provider_instances"
}

func upDropProviderStatus(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&providerStatusSnapshot{}, "status_json") {
		return nil
	}
	if err := transaction.Exec("ALTER TABLE provider_instances DROP COLUMN status_json").Error; err != nil {
		return fmt.Errorf("drop provider_instances.status_json: %w", err)
	}
	return nil
}
