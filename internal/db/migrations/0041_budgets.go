// Budgets own migration version 28 of the durable database.
//
// Version 28 adds the spend budgets of the operator. A deleted provider or
// router token takes its budgets along.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type budgetProviderReference struct {
	ID string `gorm:"primaryKey"`
}

// TableName pins the provider instances table name.
func (budgetProviderReference) TableName() string { return "provider_instances" }

type budgetTokenReference struct {
	ID string `gorm:"primaryKey"`
}

// TableName pins the router tokens table name.
func (budgetTokenReference) TableName() string { return "router_tokens" }

type budgetSnapshot struct {
	ID               string                   `gorm:"primaryKey"`
	Name             string                   `gorm:"not null"`
	AmountMicroUSD   int64                    `gorm:"column:amount_micro_usd;not null;check:amount_micro_usd > 0"`
	Period           string                   `gorm:"not null;check:period IN ('day','week','month','year','none')"`
	ProviderID       *string                  `gorm:"index;check:provider_id IS NULL OR token_id IS NULL"`
	Provider         *budgetProviderReference `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	TokenID          *string                  `gorm:"index"`
	Token            *budgetTokenReference    `gorm:"foreignKey:TokenID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Measure          string                   `gorm:"not null;check:measure IN ('charge','value')"`
	AlertsJSON       string                   `gorm:"column:alerts;not null"`
	Enforce          bool                     `gorm:"not null"`
	BaselineMicroUSD int64                    `gorm:"column:baseline_micro_usd;not null;default:0"`
	CreatedAt        time.Time                `gorm:"not null"`
	UpdatedAt        time.Time                `gorm:"not null"`
}

// TableName pins the budgets table name.
func (budgetSnapshot) TableName() string { return "budgets" }

func upBudgets(transaction *gorm.DB) error {
	if err := transaction.Migrator().CreateTable(&budgetSnapshot{}); err != nil {
		return fmt.Errorf("create budgets: %w", err)
	}
	return nil
}
