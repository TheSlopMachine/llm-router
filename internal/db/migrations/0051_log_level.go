// Log level owns migration version 33 of the durable database.
//
// Version 33 rebuilds instance_settings with the persisted log_level column
// and its CHECK constraint. GORM AddColumn drops CHECK constraints on SQLite.
// Empty follows LLM_ROUTER_LOG_LEVEL.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type instanceBeforeLogLevelSnapshot struct {
	ID                int64     `gorm:"primaryKey;check:id = 1"`
	DisableTelemetry  bool      `gorm:"not null"`
	ModelsFilter      string    `gorm:"not null;check:models_filter IN ('all','enabled','disabled')"`
	ProxyMaxChecks    int       `gorm:"not null;default:0"`
	ProxyDisabled     bool      `gorm:"not null;default:false"`
	ProxyPoolDisabled bool      `gorm:"not null;default:false"`
	DirectIPv6        bool      `gorm:"column:direct_ipv6;not null;default:false"`
	TimeZone          string    `gorm:"not null;default:''"`
	WeekStart         int       `gorm:"not null"`
	UpdatedAt         time.Time `gorm:"not null"`
}

// TableName pins the original instance settings table name.
func (instanceBeforeLogLevelSnapshot) TableName() string {
	return "instance_settings"
}

type instanceWithLogLevelSnapshot struct {
	ID                int64     `gorm:"primaryKey;check:id = 1"`
	DisableTelemetry  bool      `gorm:"not null"`
	ModelsFilter      string    `gorm:"not null;check:models_filter IN ('all','enabled','disabled')"`
	ProxyMaxChecks    int       `gorm:"not null;default:0"`
	ProxyDisabled     bool      `gorm:"not null;default:false"`
	ProxyPoolDisabled bool      `gorm:"not null;default:false"`
	DirectIPv6        bool      `gorm:"column:direct_ipv6;not null;default:false"`
	TimeZone          string    `gorm:"not null;default:''"`
	WeekStart         int       `gorm:"not null"`
	LogLevel          string    `gorm:"column:log_level;not null;default:'';check:log_level IN ('','debug','info','warn','error')"`
	UpdatedAt         time.Time `gorm:"not null"`
}

// TableName pins the temporary table name during rebuild.
func (instanceWithLogLevelSnapshot) TableName() string {
	return "instance_settings_with_log_level"
}

func upLogLevel(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasColumn(&instanceBeforeLogLevelSnapshot{}, "log_level") {
		return nil
	}
	var existing []instanceBeforeLogLevelSnapshot
	if err := transaction.Find(&existing).Error; err != nil {
		return fmt.Errorf("read instance_settings: %w", err)
	}
	if migrator.HasTable(&instanceWithLogLevelSnapshot{}) {
		if err := migrator.DropTable(&instanceWithLogLevelSnapshot{}); err != nil {
			return fmt.Errorf("drop stale instance_settings_with_log_level: %w", err)
		}
	}
	if err := migrator.CreateTable(&instanceWithLogLevelSnapshot{}); err != nil {
		return fmt.Errorf("create instance_settings_with_log_level: %w", err)
	}
	if len(existing) > 0 {
		copied := make([]instanceWithLogLevelSnapshot, len(existing))
		for i, row := range existing {
			copied[i] = instanceWithLogLevelSnapshot{
				ID:                row.ID,
				DisableTelemetry:  row.DisableTelemetry,
				ModelsFilter:      row.ModelsFilter,
				ProxyMaxChecks:    row.ProxyMaxChecks,
				ProxyDisabled:     row.ProxyDisabled,
				ProxyPoolDisabled: row.ProxyPoolDisabled,
				DirectIPv6:        row.DirectIPv6,
				TimeZone:          row.TimeZone,
				WeekStart:         row.WeekStart,
				LogLevel:          "",
				UpdatedAt:         row.UpdatedAt,
			}
		}
		if err := transaction.Create(&copied).Error; err != nil {
			return fmt.Errorf("copy instance_settings: %w", err)
		}
	}
	if err := migrator.DropTable(&instanceBeforeLogLevelSnapshot{}); err != nil {
		return fmt.Errorf("drop old instance_settings: %w", err)
	}
	if err := migrator.RenameTable("instance_settings_with_log_level", "instance_settings"); err != nil {
		return fmt.Errorf("rename instance_settings: %w", err)
	}
	return nil
}
