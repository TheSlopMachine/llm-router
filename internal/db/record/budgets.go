package record

import "time"

// Budget is one spend budget of the operator. It covers one provider, one
// router token, or all requests when both references are nil.
type Budget struct {
	ID             string            `gorm:"primaryKey"`
	Name           string            `gorm:"not null"`
	AmountMicroUSD int64             `gorm:"column:amount_micro_usd;not null;check:amount_micro_usd > 0"`
	Period         string            `gorm:"not null;check:period IN ('day','week','month','year','none')"`
	ProviderID     *string           `gorm:"index;check:provider_id IS NULL OR token_id IS NULL"`
	Provider       *ProviderInstance `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	TokenID        *string           `gorm:"index"`
	Token          *RouterToken      `gorm:"foreignKey:TokenID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Measure        string            `gorm:"not null;check:measure IN ('charge','value')"`
	// Alerts are remaining shares in percent.
	Alerts  []int `gorm:"serializer:json;column:alerts;not null"`
	Enforce bool  `gorm:"not null"`
	// BaselineMicroUSD is what a budget without a period finds spent on the
	// day it was created. That spend does not count.
	BaselineMicroUSD int64     `gorm:"column:baseline_micro_usd;not null;default:0"`
	CreatedAt        time.Time `gorm:"not null"`
	UpdatedAt        time.Time `gorm:"not null"`
}

// TableName pins the budgets table name.
func (Budget) TableName() string {
	return "budgets"
}
