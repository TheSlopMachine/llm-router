package record

import (
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
)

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
	// Consumed is what requests used since the reading.
	Consumed float64 `gorm:"not null;default:0"`
	// ExhaustedUntil is set while the scope skips routing.
	ExhaustedUntil *time.Time `gorm:"index"`
	// Refusals counts the closures in a row whose end nobody knew.
	Refusals int `gorm:"not null;default:0"`
}

// TableName pins the meter states table name.
func (MeterState) TableName() string {
	return "meter_states"
}

// CredentialBlock closes a credential, or one model or meter group of it,
// for a reason no meter describes.
type CredentialBlock struct {
	ProviderID   string    `gorm:"primaryKey"`
	CredentialID string    `gorm:"primaryKey"`
	Model        string    `gorm:"primaryKey"`
	Group        string    `gorm:"primaryKey;column:meter_group"`
	Reason       string    `gorm:"not null"`
	Code         string    `gorm:"not null;default:''"`
	Until        time.Time `gorm:"not null"`
	// Refusals counts the blocks in a row whose end nobody knew.
	Refusals int `gorm:"not null"`
}

// TableName pins the credential blocks table name.
func (CredentialBlock) TableName() string {
	return "credential_blocks"
}

// MeterSample is the state of one meter scope at the end of a tier bucket.
type MeterSample struct {
	Granularity  calendar.Tier `gorm:"primaryKey"`
	Timestamp    time.Time     `gorm:"primaryKey"`
	ProviderID   string        `gorm:"primaryKey"`
	Meter        string        `gorm:"primaryKey"`
	CredentialID string        `gorm:"primaryKey"`
	Model        string        `gorm:"primaryKey"`
	Group        string        `gorm:"primaryKey;column:meter_group"`
	Exit         string        `gorm:"primaryKey"`
	Used         *float64      `gorm:""`
	Limit        *float64      `gorm:"column:meter_limit"`
	Remaining    *float64      `gorm:""`
	Fraction     *float64      `gorm:""`
	ResetsAt     *time.Time    `gorm:""`
	Exhausted    bool          `gorm:"not null"`
}

// TableName pins the meter samples table name.
func (MeterSample) TableName() string {
	return "meter_samples"
}

// MeterConsumption is what one model used of a meter scope in a tier
// bucket, in the meter unit. ConsumedBy is "" for use outside this router.
type MeterConsumption struct {
	Granularity  calendar.Tier `gorm:"primaryKey"`
	Timestamp    time.Time     `gorm:"primaryKey"`
	ProviderID   string        `gorm:"primaryKey"`
	Meter        string        `gorm:"primaryKey"`
	CredentialID string        `gorm:"primaryKey"`
	Model        string        `gorm:"primaryKey"`
	Group        string        `gorm:"primaryKey;column:meter_group"`
	Exit         string        `gorm:"primaryKey"`
	ConsumedBy   string        `gorm:"primaryKey"`
	Amount       float64       `gorm:"not null"`
	// Attributed is the part of Amount that was split between models by
	// their tokens, because the upstream reports no amount per request.
	Attributed float64 `gorm:"not null"`
}

// TableName pins the meter consumption table name.
func (MeterConsumption) TableName() string {
	return "meter_consumption"
}
