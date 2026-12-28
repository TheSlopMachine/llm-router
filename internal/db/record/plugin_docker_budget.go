package record

import "time"

// PluginDockerBudget is the operator CPU and memory budget of one plugin's
// Docker containers. No row means the default budget from docker.limits.
type PluginDockerBudget struct {
	PluginID      string    `gorm:"primaryKey"`
	Plugin        Plugin    `gorm:"foreignKey:PluginID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	CPUMillicores int64     `gorm:"column:cpu_millicores;not null"`
	MemoryBytes   int64     `gorm:"column:memory_bytes;not null"`
	UpdatedAt     time.Time `gorm:"not null"`
}

// TableName pins the plugin Docker budgets table name.
func (PluginDockerBudget) TableName() string {
	return "plugin_docker_budgets"
}
