package record

import "time"

// MeterState is the latest reading of one meter scope. The key columns
// that a meter's scope does not use hold "".
type MeterState struct {
	ProviderID   string     `gorm:"primaryKey"`
	Meter        string     `gorm:"primaryKey"`
	CredentialID string     `gorm:"primaryKey"`
	Model        string     `gorm:"primaryKey"`
	Group        string     `gorm:"primaryKey;column:meter_group"`
	Exit         string     `gorm:"primaryKey"`
	Scope        string     `gorm:"not null"`
	Title        string     `gorm:"not null"`
	Used         *float64   `gorm:""`
	Limit        *float64   `gorm:"column:meter_limit"`
	Remaining    *float64   `gorm:""`
	Fraction     *float64   `gorm:""`
	ResetsAt     *time.Time `gorm:""`
	ObservedAt   time.Time  `gorm:"not null"`
	// ExhaustedUntil is set while the scope skips routing.
	ExhaustedUntil *time.Time `gorm:"index"`
}

// TableName pins the meter states table name.
func (MeterState) TableName() string {
	return "meter_states"
}
