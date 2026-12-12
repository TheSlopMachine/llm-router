// Model chat limits owns migration version 7 of the cache file.
//
// Version 7 adds the chat limits of a model card to model_infos: streaming
// (NULL when the plugin does not say, false when the model cannot stream)
// and max_messages (0 when uncapped).
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type cacheModelInfoChatLimits struct {
	ProviderID  string `gorm:"primaryKey"`
	ModelName   string `gorm:"primaryKey"`
	Streaming   *bool  `gorm:""`
	MaxMessages int64  `gorm:"not null;default:0"`
}

// TableName pins the model infos table name.
func (cacheModelInfoChatLimits) TableName() string {
	return "model_infos"
}

func upCacheModelChatLimits(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, column := range []string{"streaming", "max_messages"} {
		if migrator.HasColumn(&cacheModelInfoChatLimits{}, column) {
			continue
		}
		if err := migrator.AddColumn(&cacheModelInfoChatLimits{}, column); err != nil {
			return fmt.Errorf("add model_infos.%s: %w", column, err)
		}
	}
	return nil
}
