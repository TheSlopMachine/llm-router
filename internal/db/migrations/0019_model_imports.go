// Model imports owns migration version 3 of the cache file.
//
// Version 3 creates model_imports: the models a provider's model import
// already handled. It seeds the table from the cached model rows, so the
// first import after the upgrade probes only models that are really new.
package migrations

import (
	"context"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type cacheModelImport struct {
	ProviderID string `gorm:"primaryKey"`
	ModelName  string `gorm:"primaryKey"`
}

// TableName pins the model imports table name.
func (cacheModelImport) TableName() string {
	return "model_imports"
}

func upCacheModelImports(transaction *gorm.DB) error {
	ctx := context.Background()
	if err := transaction.Migrator().CreateTable(&cacheModelImport{}); err != nil {
		return fmt.Errorf("create model_imports: %w", err)
	}
	cached, err := query.Find[cacheModelInfo](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read cached models: %w", err)
	}
	if len(cached) == 0 {
		return nil
	}
	rows := make([]cacheModelImport, 0, len(cached))
	for _, model := range cached {
		rows = append(rows, cacheModelImport{ProviderID: model.ProviderID, ModelName: model.ModelName})
	}
	if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{DoNothing: true}); err != nil {
		return fmt.Errorf("seed model_imports: %w", err)
	}
	return nil
}
