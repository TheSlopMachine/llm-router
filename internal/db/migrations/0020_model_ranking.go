// Model ranking owns migration version 4 of the cache file.
//
// Version 4 creates model_ranking: the last downloaded Veritas ranking.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheModelRanking struct {
	ID           int64     `gorm:"primaryKey;check:id = 1"`
	Body         string    `gorm:"not null"`
	DownloadedAt time.Time `gorm:"not null"`
}

// TableName pins the model ranking table name.
func (cacheModelRanking) TableName() string {
	return "model_ranking"
}

func upCacheModelRanking(transaction *gorm.DB) error {
	if err := transaction.Migrator().CreateTable(&cacheModelRanking{}); err != nil {
		return fmt.Errorf("create model_ranking: %w", err)
	}
	return nil
}
