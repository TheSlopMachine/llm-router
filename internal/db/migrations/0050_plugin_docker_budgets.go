// Plugin Docker budgets own migration version 32 of the durable database.
//
// Version 32 stores the operator CPU and memory budget of each opt-in
// Docker plugin. A deleted plugin takes its budget along. The table stays
// out of backups, same as Docker connection settings.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type pluginDockerBudgetPluginReference struct {
	ID string `gorm:"primaryKey"`
}

// TableName pins the plugins table name.
func (pluginDockerBudgetPluginReference) TableName() string { return "plugins" }

type pluginDockerBudgetSnapshot struct {
	PluginID      string                             `gorm:"primaryKey"`
	Plugin        *pluginDockerBudgetPluginReference `gorm:"foreignKey:PluginID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	CPUMillicores int64                              `gorm:"column:cpu_millicores;not null"`
	MemoryBytes   int64                              `gorm:"column:memory_bytes;not null"`
	UpdatedAt     time.Time                          `gorm:"not null"`
}

// TableName pins the plugin Docker budgets table name.
func (pluginDockerBudgetSnapshot) TableName() string { return "plugin_docker_budgets" }

func upPluginDockerBudgets(transaction *gorm.DB) error {
	if err := transaction.Migrator().CreateTable(&pluginDockerBudgetSnapshot{}); err != nil {
		return fmt.Errorf("create plugin_docker_budgets: %w", err)
	}
	return nil
}
