// Model account status owns migration version 23 of the cache file.
//
// Version 23 adds error codes to credential_blocks so exhaustion and UI
// views distinguish terminal errors from transient cooldowns, and creates
// model_check_states to persist model probe outcomes per credential.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheCredentialBlockCodeColumn struct {
	Code string `gorm:"not null;default:''"`
}

// TableName pins the credential blocks table name.
func (cacheCredentialBlockCodeColumn) TableName() string { return "credential_blocks" }

type cacheModelCheckState struct {
	ProviderID   string    `gorm:"primaryKey"`
	ModelName    string    `gorm:"primaryKey"`
	CredentialID string    `gorm:"primaryKey"`
	OK           bool      `gorm:"not null"`
	LatencyMs    int64     `gorm:"not null"`
	Code         string    `gorm:"not null;default:''"`
	Summary      string    `gorm:"not null;default:''"`
	Error        string    `gorm:"not null;default:''"`
	CheckedAt    time.Time `gorm:"not null"`
}

// TableName pins the model check states table name.
func (cacheModelCheckState) TableName() string { return "model_check_states" }

func upCacheModelAccountStatus(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&cacheCredentialBlockCodeColumn{}, "Code") {
		if err := migrator.AddColumn(&cacheCredentialBlockCodeColumn{}, "Code"); err != nil {
			return fmt.Errorf("add credential_blocks.code: %w", err)
		}
	}
	if !migrator.HasTable(&cacheModelCheckState{}) {
		if err := migrator.CreateTable(&cacheModelCheckState{}); err != nil {
			return fmt.Errorf("create model_check_states: %w", err)
		}
	}
	return nil
}
