// Datasets own migration version 15 of the cache file.
//
// Version 15 replaces model_ranking with datasets: one row per public data
// file the router downloads (model ranking, price catalog, exchange rates).
// The stored ranking moves over.
package migrations

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

type cacheDataset struct {
	Name         string    `gorm:"primaryKey"`
	Body         []byte    `gorm:"not null"`
	DownloadedAt time.Time `gorm:"not null"`
}

// TableName pins the datasets table name.
func (cacheDataset) TableName() string {
	return "datasets"
}

func upCacheDatasets(transaction *gorm.DB) error {
	ctx := context.Background()
	migrator := transaction.Migrator()
	if err := migrator.CreateTable(&cacheDataset{}); err != nil {
		return fmt.Errorf("create datasets: %w", err)
	}
	rankings, err := query.Find[cacheModelRanking](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load model ranking: %w", err)
	}
	for _, ranking := range rankings {
		row := cacheDataset{Name: "ranking", Body: []byte(ranking.Body), DownloadedAt: ranking.DownloadedAt}
		if err := query.Create(ctx, transaction, &row); err != nil {
			return fmt.Errorf("move model ranking: %w", err)
		}
	}
	if err := migrator.DropTable(&cacheModelRanking{}); err != nil {
		return fmt.Errorf("drop model_ranking: %w", err)
	}
	return nil
}
