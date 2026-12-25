// Orphan credentials own migration version 30 of the durable database.
//
// Version 30 rebuilds the credentials table without the foreign key to
// provider_instances so uninstalling a plugin keeps its credentials as
// orphans until the plugin returns or the administrator deletes them.
// Child rows that reference credentials(id) are saved and restored around
// the table swap so SQLite foreign key enforcement stays on throughout.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type orphanCredentialReadSnapshot struct {
	ID              string     `gorm:"primaryKey"`
	ProviderID      string     `gorm:"not null"`
	Label           string     `gorm:"not null"`
	Data            *string    `gorm:""`
	ExpiresAt       *time.Time `gorm:""`
	LastUsedAt      *time.Time `gorm:""`
	RequestCount    int64      `gorm:"not null"`
	SuccessCount    int64      `gorm:"not null"`
	FailureCount    int64      `gorm:"not null"`
	Disabled        bool       `gorm:"not null"`
	DisabledBy      string     `gorm:"not null"`
	DisabledReason  string     `gorm:"not null"`
	DisabledAt      *time.Time `gorm:""`
	SortOrder       int        `gorm:"not null"`
	StatusJSON      string     `gorm:"not null;default:''"`
	Billing         string     `gorm:"not null;default:''"`
	MigratedVersion string     `gorm:"not null;default:''"`
	CreatedAt       time.Time  `gorm:"not null"`
	UpdatedAt       time.Time  `gorm:"not null"`
}

func (orphanCredentialReadSnapshot) TableName() string {
	return "credentials"
}

type orphanCredentialTempSnapshot struct {
	ID              string     `gorm:"primaryKey"`
	ProviderID      string     `gorm:"not null;index"`
	Label           string     `gorm:"not null"`
	Data            *string    `gorm:""`
	ExpiresAt       *time.Time `gorm:"index"`
	LastUsedAt      *time.Time `gorm:""`
	RequestCount    int64      `gorm:"not null"`
	SuccessCount    int64      `gorm:"not null"`
	FailureCount    int64      `gorm:"not null"`
	Disabled        bool       `gorm:"not null"`
	DisabledBy      string     `gorm:"not null"`
	DisabledReason  string     `gorm:"not null"`
	DisabledAt      *time.Time `gorm:""`
	SortOrder       int        `gorm:"not null"`
	StatusJSON      string     `gorm:"not null;default:''"`
	Billing         string     `gorm:"not null;default:''"`
	MigratedVersion string     `gorm:"not null;default:''"`
	CreatedAt       time.Time  `gorm:"not null"`
	UpdatedAt       time.Time  `gorm:"not null"`
}

func (orphanCredentialTempSnapshot) TableName() string {
	return "credentials_orphan"
}

type orphanTokenAllowedCredentialRow struct {
	TokenID      string `gorm:"primaryKey"`
	CredentialID string `gorm:"primaryKey"`
}

func (orphanTokenAllowedCredentialRow) TableName() string {
	return "token_allowed_credentials"
}

type orphanTokenScopeCredentialRow struct {
	ScopeID      string `gorm:"primaryKey"`
	CredentialID string `gorm:"primaryKey"`
}

func (orphanTokenScopeCredentialRow) TableName() string {
	return "token_scope_credentials"
}

type orphanNetworkShareCredentialRow struct {
	ShareID      string `gorm:"primaryKey"`
	CredentialID string `gorm:"primaryKey"`
}

func (orphanNetworkShareCredentialRow) TableName() string {
	return "network_share_credentials"
}

func upOrphanCredentials(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	var credentials []orphanCredentialReadSnapshot
	if err := transaction.Find(&credentials).Error; err != nil {
		return fmt.Errorf("read credentials: %w", err)
	}
	var allowedCredentials []orphanTokenAllowedCredentialRow
	if err := transaction.Find(&allowedCredentials).Error; err != nil {
		return fmt.Errorf("read token allowed credentials: %w", err)
	}
	var scopeCredentials []orphanTokenScopeCredentialRow
	if err := transaction.Find(&scopeCredentials).Error; err != nil {
		return fmt.Errorf("read token scope credentials: %w", err)
	}
	var shareCredentials []orphanNetworkShareCredentialRow
	if err := transaction.Find(&shareCredentials).Error; err != nil {
		return fmt.Errorf("read network share credentials: %w", err)
	}

	everything := transaction.Session(&gorm.Session{AllowGlobalUpdate: true})
	if len(allowedCredentials) > 0 {
		if err := everything.Delete(&orphanTokenAllowedCredentialRow{}).Error; err != nil {
			return fmt.Errorf("clear token allowed credentials: %w", err)
		}
	}
	if len(scopeCredentials) > 0 {
		if err := everything.Delete(&orphanTokenScopeCredentialRow{}).Error; err != nil {
			return fmt.Errorf("clear token scope credentials: %w", err)
		}
	}
	if len(shareCredentials) > 0 {
		if err := everything.Delete(&orphanNetworkShareCredentialRow{}).Error; err != nil {
			return fmt.Errorf("clear network share credentials: %w", err)
		}
	}

	if err := migrator.CreateTable(&orphanCredentialTempSnapshot{}); err != nil {
		return fmt.Errorf("create credentials_orphan: %w", err)
	}
	if len(credentials) > 0 {
		rows := make([]orphanCredentialTempSnapshot, len(credentials))
		for i, row := range credentials {
			rows[i] = orphanCredentialTempSnapshot(row)
		}
		if err := transaction.CreateInBatches(&rows, 500).Error; err != nil {
			return fmt.Errorf("copy credentials: %w", err)
		}
	}
	if err := migrator.DropTable(&orphanCredentialReadSnapshot{}); err != nil {
		return fmt.Errorf("drop old credentials: %w", err)
	}
	if err := migrator.RenameTable("credentials_orphan", "credentials"); err != nil {
		return fmt.Errorf("rename credentials: %w", err)
	}

	if len(allowedCredentials) > 0 {
		if err := transaction.CreateInBatches(&allowedCredentials, 500).Error; err != nil {
			return fmt.Errorf("restore token allowed credentials: %w", err)
		}
	}
	if len(scopeCredentials) > 0 {
		if err := transaction.CreateInBatches(&scopeCredentials, 500).Error; err != nil {
			return fmt.Errorf("restore token scope credentials: %w", err)
		}
	}
	if len(shareCredentials) > 0 {
		if err := transaction.CreateInBatches(&shareCredentials, 500).Error; err != nil {
			return fmt.Errorf("restore network share credentials: %w", err)
		}
	}
	return nil
}
