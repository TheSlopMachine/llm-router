// Meter states own migration version 13 of the cache file.
//
// Version 13 adds the latest reading of every meter scope that plugins
// report. The rows are rebuildable: without them a meter is unknown until
// its next reading.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type cacheMeterState struct {
	ProviderID     string     `gorm:"primaryKey"`
	Meter          string     `gorm:"primaryKey"`
	CredentialID   string     `gorm:"primaryKey"`
	Model          string     `gorm:"primaryKey"`
	Group          string     `gorm:"primaryKey;column:meter_group"`
	Exit           string     `gorm:"primaryKey"`
	Scope          string     `gorm:"not null"`
	Title          string     `gorm:"not null"`
	Used           *float64   `gorm:""`
	Limit          *float64   `gorm:"column:meter_limit"`
	Remaining      *float64   `gorm:""`
	Fraction       *float64   `gorm:""`
	ResetsAt       *time.Time `gorm:""`
	ObservedAt     time.Time  `gorm:"not null"`
	ExhaustedUntil *time.Time `gorm:"index"`
}

// TableName pins the meter states table name.
func (cacheMeterState) TableName() string {
	return "meter_states"
}

func upCacheMeterStates(transaction *gorm.DB) error {
	if err := transaction.Migrator().CreateTable(&cacheMeterState{}); err != nil {
		return fmt.Errorf("create meter states: %w", err)
	}
	return nil
}
