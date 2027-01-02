// Plugins auto-update owns migration version 36 of the durable database.
//
// Version 36 rebuilds instance_settings with plugins_auto_update because GORM
// AddColumn drops CHECK constraints on SQLite.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type instanceBeforePluginsAutoUpdateSnapshot struct {
	ID                int64     `gorm:"primaryKey;check:id = 1"`
	DisableTelemetry  bool      `gorm:"not null"`
	ModelsFilter      string    `gorm:"not null;check:models_filter IN ('all','enabled','disabled')"`
	ProxyMaxChecks    int       `gorm:"not null;default:0"`
	ProxyDisabled     bool      `gorm:"not null;default:false"`
	ProxyPoolDisabled bool      `gorm:"not null;default:false"`
	DirectIPv6        bool      `gorm:"column:direct_ipv6;not null;default:false"`
	MaxUploadBytes    int64     `gorm:"column:max_upload_bytes;not null;default:33554432;check:max_upload_bytes >= 1048576 AND max_upload_bytes <= 536870912"`
	FetchRemoteURLs   bool      `gorm:"column:fetch_remote_urls;not null;default:false"`
	TimeZone          string    `gorm:"not null;default:''"`
	WeekStart         int       `gorm:"not null"`
	LogLevel          string    `gorm:"column:log_level;not null;default:'';check:log_level IN ('','debug','info','warn','error')"`
	UpdatedAt         time.Time `gorm:"not null"`
}

func (instanceBeforePluginsAutoUpdateSnapshot) TableName() string {
	return "instance_settings"
}

type instanceWithPluginsAutoUpdateSnapshot struct {
	ID                int64     `gorm:"primaryKey;check:id = 1"`
	DisableTelemetry  bool      `gorm:"not null"`
	ModelsFilter      string    `gorm:"not null;check:models_filter IN ('all','enabled','disabled')"`
	ProxyMaxChecks    int       `gorm:"not null;default:0"`
	ProxyDisabled     bool      `gorm:"not null;default:false"`
	ProxyPoolDisabled bool      `gorm:"not null;default:false"`
	DirectIPv6        bool      `gorm:"column:direct_ipv6;not null;default:false"`
	MaxUploadBytes    int64     `gorm:"column:max_upload_bytes;not null;default:33554432;check:max_upload_bytes >= 1048576 AND max_upload_bytes <= 536870912"`
	FetchRemoteURLs   bool      `gorm:"column:fetch_remote_urls;not null;default:false"`
	PluginsAutoUpdate bool      `gorm:"column:plugins_auto_update;not null;default:false"`
	TimeZone          string    `gorm:"not null;default:''"`
	WeekStart         int       `gorm:"not null"`
	LogLevel          string    `gorm:"column:log_level;not null;default:'';check:log_level IN ('','debug','info','warn','error')"`
	UpdatedAt         time.Time `gorm:"not null"`
}

func (instanceWithPluginsAutoUpdateSnapshot) TableName() string {
	return "instance_settings_with_plugins_auto_update"
}

func upPluginsAutoUpdate(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasColumn(&instanceBeforePluginsAutoUpdateSnapshot{}, "plugins_auto_update") {
		return nil
	}
	var existing []instanceBeforePluginsAutoUpdateSnapshot
	if err := transaction.Find(&existing).Error; err != nil {
		return fmt.Errorf("read instance_settings: %w", err)
	}
	if migrator.HasTable(&instanceWithPluginsAutoUpdateSnapshot{}) {
		if err := migrator.DropTable(&instanceWithPluginsAutoUpdateSnapshot{}); err != nil {
			return fmt.Errorf("drop stale instance_settings_with_plugins_auto_update: %w", err)
		}
	}
	if err := migrator.CreateTable(&instanceWithPluginsAutoUpdateSnapshot{}); err != nil {
		return fmt.Errorf("create instance_settings_with_plugins_auto_update: %w", err)
	}
	if len(existing) > 0 {
		copied := make([]instanceWithPluginsAutoUpdateSnapshot, len(existing))
		for i, row := range existing {
			copied[i] = instanceWithPluginsAutoUpdateSnapshot{
				ID:                row.ID,
				DisableTelemetry:  row.DisableTelemetry,
				ModelsFilter:      row.ModelsFilter,
				ProxyMaxChecks:    row.ProxyMaxChecks,
				ProxyDisabled:     row.ProxyDisabled,
				ProxyPoolDisabled: row.ProxyPoolDisabled,
				DirectIPv6:        row.DirectIPv6,
				MaxUploadBytes:    row.MaxUploadBytes,
				FetchRemoteURLs:   row.FetchRemoteURLs,
				PluginsAutoUpdate: false,
				TimeZone:          row.TimeZone,
				WeekStart:         row.WeekStart,
				LogLevel:          row.LogLevel,
				UpdatedAt:         row.UpdatedAt,
			}
		}
		if err := transaction.Create(&copied).Error; err != nil {
			return fmt.Errorf("copy instance_settings: %w", err)
		}
	}
	if err := migrator.DropTable(&instanceBeforePluginsAutoUpdateSnapshot{}); err != nil {
		return fmt.Errorf("drop old instance_settings: %w", err)
	}
	if err := migrator.RenameTable("instance_settings_with_plugins_auto_update", "instance_settings"); err != nil {
		return fmt.Errorf("rename instance_settings: %w", err)
	}
	return nil
}
