package record

import (
	"time"

	// Registers the credential_cipher serializer used by Credential.Data.
	_ "github.com/TheSlopMachine/llm-router/internal/credentialcipher"
)

// ProviderInstance is the single persisted provider row for every type:
// lua-plugin type keys plus built-in custom and virtual.
type ProviderInstance struct {
	ID                       string         `gorm:"primaryKey"`
	Name                     string         `gorm:"not null"`
	TypeKey                  string         `gorm:"not null;index"`
	BaseURL                  *string        `gorm:""`
	ProxyPoolID              *string        `gorm:""`
	ProxyPool                *ProxyPool     `gorm:"foreignKey:ProxyPoolID;references:ID;belongsTo;constraint:OnDelete:RESTRICT"`
	ProxyCountries           []string       `gorm:"serializer:json"`
	ProxyFallback            string         `gorm:"not null;default:''"`
	ProxyStickyTTLSeconds    int            `gorm:"not null;default:0"`
	DisableFailedCredentials bool           `gorm:"not null"`
	Disabled                 bool           `gorm:"not null"`
	DisabledBy               string         `gorm:"not null"`
	DisabledReason           string         `gorm:"not null"`
	DisabledAt               *time.Time     `gorm:""`
	IsUIReadonly             bool           `gorm:"not null"`
	IsUIHidden               bool           `gorm:"not null"`
	IconURL                  string         `gorm:"not null"`
	Settings                 map[string]any `gorm:"serializer:json"`
	// StatusJSON is the plugin status line of the provider, or "".
	StatusJSON string `gorm:"not null;default:''"`
	// MigratedVersion is the plugin version the provider data migrated to.
	MigratedVersion  string    `gorm:"not null;default:''"`
	Migrating        bool      `gorm:"not null;default:false"`
	MigrationFailure string    `gorm:"not null;default:''"`
	CreatedAt        time.Time `gorm:"not null"`
	UpdatedAt        time.Time `gorm:"not null"`
}

// TableName pins the provider instances table name.
func (ProviderInstance) TableName() string {
	return "provider_instances"
}

// Credential holds one provider authentication row. Data is a JSON object
// (the shape is plugin-owned through the credential schema), encrypted at
// rest.
type Credential struct {
	ID         string           `gorm:"primaryKey"`
	ProviderID string           `gorm:"not null;index"`
	Provider   ProviderInstance `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Label      string           `gorm:"not null"`
	// Data is sealed at rest by the credentialcipher serializer
	// (AES-256-GCM); the column holds "llmr-enc:v1:<base64>" text.
	Data           map[string]any `gorm:"serializer:credential_cipher"`
	ExpiresAt      *time.Time     `gorm:"index"`
	LastUsedAt     *time.Time     `gorm:""`
	RequestCount   int64          `gorm:"not null"`
	SuccessCount   int64          `gorm:"not null"`
	FailureCount   int64          `gorm:"not null"`
	Disabled       bool           `gorm:"not null"`
	DisabledBy     string         `gorm:"not null"`
	DisabledReason string         `gorm:"not null"`
	DisabledAt     *time.Time     `gorm:""`
	SortOrder      int            `gorm:"not null"`
	// StatusJSON is the plugin status line of the credential, or "".
	StatusJSON string `gorm:"not null;default:''"`
	// Billing is the billing kind the plugin set; "" means the kind the
	// plugin declares.
	Billing string `gorm:"not null;default:''"`
	// MigratedVersion is the last data migration step the credential passed.
	MigratedVersion string    `gorm:"not null;default:''"`
	CreatedAt       time.Time `gorm:"not null"`
	UpdatedAt       time.Time `gorm:"not null"`
}

// TableName pins the credentials table name.
func (Credential) TableName() string {
	return "credentials"
}

// CredentialPark is one transient cooldown park. Expired rows read as
// missing; cleanup removes them through the Until index.
type CredentialPark struct {
	CredentialID string `gorm:"primaryKey"`
	// Scope is "" for the whole key, "model:<name>" or "key:<text>".
	Scope    string    `gorm:"primaryKey"`
	Reason   string    `gorm:"not null"`
	Until    time.Time `gorm:"not null;index:idx_credential_parks_scoped_until"`
	ParkedAt time.Time `gorm:"not null"`
}

// PluginHookOutbox is one credential hook that retries in the background.
// Data keeps the credential's last data, sealed like credential data.
type PluginHookOutbox struct {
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
func (PluginHookOutbox) TableName() string {
	return "plugin_hook_outbox"
}

// TableName pins the credential parks table name.
func (CredentialPark) TableName() string {
	return "credential_parks"
}

// CredentialHealth stamps the last detached health-check verdict.
type CredentialHealth struct {
	CredentialID string     `gorm:"primaryKey"`
	Credential   Credential `gorm:"foreignKey:CredentialID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	LastCheckAt  time.Time  `gorm:"not null"`
	LastStatus   string     `gorm:"not null"`
}

// TableName pins the credential health table name.
func (CredentialHealth) TableName() string {
	return "credential_health"
}
