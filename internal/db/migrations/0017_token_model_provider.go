// Token model provider owns migration version 16 of the durable database.
//
// A token allow-list model referenced its provider only through the
// provider/model string, so a provider delete left the row behind. Version
// 16 rebuilds token_allowed_models with a provider_id column under a
// foreign key that cascades on provider delete. The provider part is the
// text before the first '/'. Rows whose provider is gone or whose model
// identifier has no provider or model part are dropped.
package migrations

import (
	"context"
	"fmt"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
)

type tokenAllowedModelProviderSnapshot struct {
	TokenID    string                   `gorm:"primaryKey"`
	Token      routerTokenSnapshot      `gorm:"foreignKey:TokenID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	ModelID    string                   `gorm:"primaryKey"`
	ProviderID string                   `gorm:"not null;index"`
	Provider   providerInstanceSnapshot `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
}

// TableName pins the token allowed models table name.
func (tokenAllowedModelProviderSnapshot) TableName() string {
	return "token_allowed_models"
}

func upTokenModelProvider(transaction *gorm.DB) error {
	ctx := context.Background()
	previous, err := query.Find[tokenAllowedModelSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read token allowed models: %w", err)
	}
	providers, err := query.Find[providerInstanceSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read providers: %w", err)
	}
	providerExists := make(map[string]bool, len(providers))
	for _, row := range providers {
		providerExists[row.ID] = true
	}
	kept := []tokenAllowedModelProviderSnapshot{}
	for _, row := range previous {
		separator := strings.Index(row.ModelID, "/")
		if separator <= 0 || separator == len(row.ModelID)-1 {
			continue
		}
		providerID := row.ModelID[:separator]
		if !providerExists[providerID] {
			continue
		}
		kept = append(kept, tokenAllowedModelProviderSnapshot{TokenID: row.TokenID, ModelID: row.ModelID, ProviderID: providerID})
	}
	migrator := transaction.Migrator()
	if err := migrator.DropTable(&tokenAllowedModelSnapshot{}); err != nil {
		return fmt.Errorf("drop token_allowed_models: %w", err)
	}
	if err := migrator.CreateTable(&tokenAllowedModelProviderSnapshot{}); err != nil {
		return fmt.Errorf("create token_allowed_models: %w", err)
	}
	if len(kept) == 0 {
		return nil
	}
	if err := query.CreateInBatches(ctx, transaction, &kept, 500); err != nil {
		return fmt.Errorf("write token allowed models: %w", err)
	}
	return nil
}
