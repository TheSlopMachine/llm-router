// Plugin API 3 owns migration version 24 of the durable database file and
// version 11 of the cache file.
//
// Durable version 24 adds credential status, billing kind and migration
// progress, provider status and migration progress, and the outbox of
// credential hooks that retry in the background. Cache version 11 makes
// credential parks scoped: the whole key, one model or one key text.
package migrations

import (
	"fmt"
	"time"

	// Registers the credential_cipher serializer of the outbox data.
	_ "github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"gorm.io/gorm"
)

type credentialPluginStateSnapshot struct {
	ID              string `gorm:"primaryKey"`
	StatusJSON      string `gorm:"not null;default:''"`
	Billing         string `gorm:"not null;default:''"`
	MigratedVersion string `gorm:"not null;default:''"`
}

// TableName pins the credentials table name.
func (credentialPluginStateSnapshot) TableName() string {
	return "credentials"
}

type providerPluginStateSnapshot struct {
	ID               string `gorm:"primaryKey"`
	StatusJSON       string `gorm:"not null;default:''"`
	MigratedVersion  string `gorm:"not null;default:''"`
	Migrating        bool   `gorm:"not null;default:false"`
	MigrationFailure string `gorm:"not null;default:''"`
}

// TableName pins the provider instances table name.
func (providerPluginStateSnapshot) TableName() string {
	return "provider_instances"
}

type pluginHookOutboxSnapshot struct {
	ID           string         `gorm:"primaryKey"`
	PluginID     string         `gorm:"not null;index"`
	ProviderID   string         `gorm:"not null;index"`
	TypeKey      string         `gorm:"not null"`
	Hook         string         `gorm:"not null"`
	CredentialID string         `gorm:"not null"`
	Label        string         `gorm:"not null"`
	Data         map[string]any `gorm:"serializer:credential_cipher"`
	ExpiresAt    *time.Time     `gorm:""`
	Attempts     int            `gorm:"not null"`
	NextAt       time.Time      `gorm:"not null;index"`
	LastError    string         `gorm:"not null;default:''"`
	CreatedAt    time.Time      `gorm:"not null"`
}

// TableName pins the plugin hook outbox table name.
func (pluginHookOutboxSnapshot) TableName() string {
	return "plugin_hook_outbox"
}

func upPluginAPIThree(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, column := range []string{"StatusJSON", "Billing", "MigratedVersion"} {
		if !migrator.HasColumn(&credentialPluginStateSnapshot{}, column) {
			if err := migrator.AddColumn(&credentialPluginStateSnapshot{}, column); err != nil {
				return fmt.Errorf("add credentials %s: %w", column, err)
			}
		}
	}
	for _, column := range []string{"StatusJSON", "MigratedVersion", "Migrating", "MigrationFailure"} {
		if !migrator.HasColumn(&providerPluginStateSnapshot{}, column) {
			if err := migrator.AddColumn(&providerPluginStateSnapshot{}, column); err != nil {
				return fmt.Errorf("add provider instances %s: %w", column, err)
			}
		}
	}
	if err := migrator.CreateTable(&pluginHookOutboxSnapshot{}); err != nil {
		return fmt.Errorf("create plugin hook outbox: %w", err)
	}
	return nil
}

type cacheScopedCredentialPark struct {
	CredentialID string    `gorm:"primaryKey"`
	Scope        string    `gorm:"primaryKey"`
	Reason       string    `gorm:"not null"`
	Until        time.Time `gorm:"not null;index:idx_credential_parks_scoped_until"`
	ParkedAt     time.Time `gorm:"not null"`
}

// TableName pins the rebuilt parks table name.
func (cacheScopedCredentialPark) TableName() string {
	return "credential_parks_scoped"
}

type cacheUnscopedCredentialPark struct {
	CredentialID string    `gorm:"primaryKey"`
	Reason       string    `gorm:"not null"`
	Until        time.Time `gorm:"not null"`
	ParkedAt     time.Time `gorm:"not null"`
}

// TableName pins the old parks table name.
func (cacheUnscopedCredentialPark) TableName() string {
	return "credential_parks"
}

type cacheRepoVersionPluginID struct {
	RepoID     string `gorm:"primaryKey"`
	Path       string `gorm:"primaryKey"`
	CommitHash string `gorm:"primaryKey"`
	PluginID   string `gorm:"not null;default:''"`
}

// TableName pins the plugin_repo_versions table name.
func (cacheRepoVersionPluginID) TableName() string {
	return "plugin_repo_versions"
}

// upCacheRepoVersionPluginID adds the manifest id to cached store versions
// and drops the cached rows, which the next sync parses again.
func upCacheRepoVersionPluginID(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&cacheRepoVersionPluginID{}, "PluginID") {
		if err := migrator.AddColumn(&cacheRepoVersionPluginID{}, "PluginID"); err != nil {
			return fmt.Errorf("add plugin_repo_versions plugin_id: %w", err)
		}
	}
	everything := transaction.Session(&gorm.Session{AllowGlobalUpdate: true})
	if err := everything.Delete(&cacheRepoVersionPluginID{}).Error; err != nil {
		return fmt.Errorf("clear cached plugin versions: %w", err)
	}
	if err := everything.Model(&cachePluginRepoSyncState{}).Update("head_commit", "").Error; err != nil {
		return fmt.Errorf("reset plugin repository sync states: %w", err)
	}
	return nil
}

func upCacheScopedParks(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if err := migrator.CreateTable(&cacheScopedCredentialPark{}); err != nil {
		return fmt.Errorf("create scoped credential parks: %w", err)
	}
	var parks []cacheUnscopedCredentialPark
	if err := transaction.Find(&parks).Error; err != nil {
		return fmt.Errorf("read credential parks: %w", err)
	}
	if len(parks) > 0 {
		rows := make([]cacheScopedCredentialPark, 0, len(parks))
		for _, park := range parks {
			rows = append(rows, cacheScopedCredentialPark{CredentialID: park.CredentialID, Reason: park.Reason, Until: park.Until, ParkedAt: park.ParkedAt})
		}
		if err := transaction.CreateInBatches(&rows, 500).Error; err != nil {
			return fmt.Errorf("copy credential parks: %w", err)
		}
	}
	if err := migrator.DropTable(&cacheUnscopedCredentialPark{}); err != nil {
		return fmt.Errorf("drop old credential parks: %w", err)
	}
	if err := migrator.RenameTable("credential_parks_scoped", "credential_parks"); err != nil {
		return fmt.Errorf("rename credential parks: %w", err)
	}
	return nil
}
