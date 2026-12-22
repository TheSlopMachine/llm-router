// Credential blocks own migration version 18 of the cache file.
//
// Version 18 replaces credential parks with blocks, which the meters service
// owns, and counts the refusals in a row of a meter. Parks are not copied:
// spent quotas were parks too, and meters hold them now.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheCredentialBlock struct {
	ProviderID   string    `gorm:"primaryKey"`
	CredentialID string    `gorm:"primaryKey"`
	Model        string    `gorm:"primaryKey"`
	Group        string    `gorm:"primaryKey;column:meter_group"`
	Reason       string    `gorm:"not null"`
	Until        time.Time `gorm:"not null"`
	Refusals     int       `gorm:"not null"`
}

// TableName pins the credential blocks table name.
func (cacheCredentialBlock) TableName() string { return "credential_blocks" }

type meterRefusalsColumn struct {
	Refusals int `gorm:"not null;default:0"`
}

// TableName pins the meter states table name.
func (meterRefusalsColumn) TableName() string { return "meter_states" }

func upCacheCredentialBlocks(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if err := migrator.CreateTable(&cacheCredentialBlock{}); err != nil {
		return fmt.Errorf("create credential_blocks: %w", err)
	}
	if err := migrator.AddColumn(&meterRefusalsColumn{}, "Refusals"); err != nil {
		return fmt.Errorf("add meter_states.refusals: %w", err)
	}
	if err := migrator.DropTable("credential_parks"); err != nil {
		return fmt.Errorf("drop credential_parks: %w", err)
	}
	return nil
}
