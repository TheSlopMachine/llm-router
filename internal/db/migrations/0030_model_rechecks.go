// Model rechecks owns migration version 9 of the cache file.
//
// Version 9 creates model_rechecks: models whose health check failed with a
// non-terminal error and are scheduled for a next-day re-check.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheModelRecheck struct {
	ProviderID  string    `gorm:"primaryKey"`
	ModelName   string    `gorm:"primaryKey"`
	Endpoint    string    `gorm:"not null"`
	NextCheckAt time.Time `gorm:"not null;index"`
	LastCode    string    `gorm:"not null;default:''"`
	UpdatedAt   time.Time `gorm:"not null"`
}

// TableName pins the model rechecks table name.
func (cacheModelRecheck) TableName() string {
	return "model_rechecks"
}

func upCacheModelRechecks(transaction *gorm.DB) error {
	if err := transaction.Migrator().CreateTable(&cacheModelRecheck{}); err != nil {
		return fmt.Errorf("create model_rechecks: %w", err)
	}
	return nil
}
