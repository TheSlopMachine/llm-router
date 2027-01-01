// Upload settings owns migration version 35 of the durable database.
//
// Version 35 rebuilds instance_settings with max_upload_bytes (and its CHECK
// constraint) and fetch_remote_urls because GORM AddColumn drops CHECK
// constraints on SQLite.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

const defaultMaxUploadBytesMigration int64 = 32 << 20

type instanceBeforeUploadSettingsSnapshot struct {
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

func (instanceBeforeUploadSettingsSnapshot) TableName() string {
	return "instance_settings"
}

type instanceWithUploadSettingsSnapshot struct {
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

func (instanceWithUploadSettingsSnapshot) TableName() string {
	return "instance_settings_with_upload_settings"
}

func upUploadSettings(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if migrator.HasColumn(&instanceBeforeUploadSettingsSnapshot{}, "max_upload_bytes") &&
		migrator.HasColumn(&instanceBeforeUploadSettingsSnapshot{}, "fetch_remote_urls") {
		return nil
	}
	var existing []instanceBeforeUploadSettingsSnapshot
	if err := transaction.Find(&existing).Error; err != nil {
		return fmt.Errorf("read instance_settings: %w", err)
	}
	if migrator.HasTable(&instanceWithUploadSettingsSnapshot{}) {
		if err := migrator.DropTable(&instanceWithUploadSettingsSnapshot{}); err != nil {
			return fmt.Errorf("drop stale instance_settings_with_upload_settings: %w", err)
		}
	}
	if err := migrator.CreateTable(&instanceWithUploadSettingsSnapshot{}); err != nil {
		return fmt.Errorf("create instance_settings_with_upload_settings: %w", err)
	}
	if len(existing) > 0 {
		copied := make([]instanceWithUploadSettingsSnapshot, len(existing))
		for i, row := range existing {
			copied[i] = instanceWithUploadSettingsSnapshot{
				ID:                row.ID,
				DisableTelemetry:  row.DisableTelemetry,
				ModelsFilter:      row.ModelsFilter,
				ProxyMaxChecks:    row.ProxyMaxChecks,
				ProxyDisabled:     row.ProxyDisabled,
				ProxyPoolDisabled: row.ProxyPoolDisabled,
				DirectIPv6:        row.DirectIPv6,
				MaxUploadBytes:    defaultMaxUploadBytesMigration,
				FetchRemoteURLs:   false,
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
	if err := migrator.DropTable(&instanceBeforeUploadSettingsSnapshot{}); err != nil {
		return fmt.Errorf("drop old instance_settings: %w", err)
	}
	if err := migrator.RenameTable("instance_settings_with_upload_settings", "instance_settings"); err != nil {
		return fmt.Errorf("rename instance_settings: %w", err)
	}
	return nil
}
