// Meter history owns migration version 17 of the cache file.
//
// Version 17 adds what a meter lost since its last reading, the history of
// meter readings and of meter consumption per model, the requested length of
// a video job, which prices videos sold per second, the upstream id of a
// stored response with the account that holds it, and which credential of a
// provider lists which model.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type meterConsumedColumn struct {
	Consumed float64 `gorm:"not null;default:0"`
}

// TableName pins the meter states table name.
func (meterConsumedColumn) TableName() string { return "meter_states" }

type videoJobSecondsColumn struct {
	Seconds int `gorm:"not null;default:0"`
}

// TableName pins the video jobs table name.
func (videoJobSecondsColumn) TableName() string { return "video_jobs" }

type responseUpstreamColumns struct {
	UpstreamID           string `gorm:"not null;default:''"`
	UpstreamProviderID   string `gorm:"not null;default:''"`
	UpstreamCredentialID string `gorm:"not null;default:''"`
}

// TableName pins the response records table name.
func (responseUpstreamColumns) TableName() string { return "response_records" }

type cachePluginCatalog struct {
	ProviderID  string `gorm:"primaryKey"`
	Credentials []byte `gorm:""`
	Groups      []byte `gorm:"not null"`
}

// TableName pins the plugin catalogs table name.
func (cachePluginCatalog) TableName() string { return "plugin_catalogs" }

type cacheMeterSample struct {
	Granularity  string     `gorm:"primaryKey"`
	Timestamp    time.Time  `gorm:"primaryKey"`
	ProviderID   string     `gorm:"primaryKey"`
	Meter        string     `gorm:"primaryKey"`
	CredentialID string     `gorm:"primaryKey"`
	Model        string     `gorm:"primaryKey"`
	Group        string     `gorm:"primaryKey;column:meter_group"`
	Exit         string     `gorm:"primaryKey"`
	Used         *float64   `gorm:""`
	Limit        *float64   `gorm:"column:meter_limit"`
	Remaining    *float64   `gorm:""`
	Fraction     *float64   `gorm:""`
	ResetsAt     *time.Time `gorm:""`
	Exhausted    bool       `gorm:"not null"`
}

// TableName pins the meter samples table name.
func (cacheMeterSample) TableName() string { return "meter_samples" }

type cacheMeterConsumption struct {
	Granularity  string    `gorm:"primaryKey"`
	Timestamp    time.Time `gorm:"primaryKey"`
	ProviderID   string    `gorm:"primaryKey"`
	Meter        string    `gorm:"primaryKey"`
	CredentialID string    `gorm:"primaryKey"`
	Model        string    `gorm:"primaryKey"`
	Group        string    `gorm:"primaryKey;column:meter_group"`
	Exit         string    `gorm:"primaryKey"`
	ConsumedBy   string    `gorm:"primaryKey"`
	Amount       float64   `gorm:"not null"`
	Attributed   float64   `gorm:"not null"`
}

// TableName pins the meter consumption table name.
func (cacheMeterConsumption) TableName() string { return "meter_consumption" }

func upCacheMeterHistory(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if err := migrator.AddColumn(&meterConsumedColumn{}, "Consumed"); err != nil {
		return fmt.Errorf("add meter_states.consumed: %w", err)
	}
	if err := migrator.AddColumn(&videoJobSecondsColumn{}, "Seconds"); err != nil {
		return fmt.Errorf("add video_jobs.seconds: %w", err)
	}
	for _, column := range []string{"UpstreamID", "UpstreamProviderID", "UpstreamCredentialID"} {
		if err := migrator.AddColumn(&responseUpstreamColumns{}, column); err != nil {
			return fmt.Errorf("add response_records %s: %w", column, err)
		}
	}
	for _, table := range []any{&cacheMeterSample{}, &cacheMeterConsumption{}, &cachePluginCatalog{}} {
		if err := migrator.CreateTable(table); err != nil {
			return fmt.Errorf("create %T: %w", table, err)
		}
	}
	return nil
}
