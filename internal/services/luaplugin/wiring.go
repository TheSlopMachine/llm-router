package luaplugin

import (
	"context"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// HealthTrigger receives credentials a failed request used, for a
// background credential test.
type HealthTrigger interface {
	SuspectFailed(pluginID, typeKey, credentialID string)
}

// Scoped parks: a park holds for a whole credential (empty scope), for
// one model ("model:<name>") or for one key ("key:<text>").
const (
	ScopeModelPrefix = "model:"
	ScopeKeyPrefix   = "key:"
)

// Park is one scoped park of a credential.
type Park struct {
	Scope  string    `json:"scope"`
	Reason string    `json:"reason,omitempty"`
	Until  time.Time `json:"until"`
}

// Status is a short state line shown for a provider or a credential.
type Status struct {
	Text   Text   `json:"text"`
	Tint   string `json:"tint"`
	Detail string `json:"detail,omitempty"`
}

// CredentialStore is the credential storage the runtime uses. Create and
// UpdateData store data as given: validation and hooks run in the runtime.
type CredentialStore interface {
	List(ctx context.Context, providerID string) ([]*models.Credential, error)
	Get(ctx context.Context, id string) (*models.Credential, error)
	Create(ctx context.Context, providerID, label string, data map[string]any, expiresAt *time.Time, billing string) (*models.Credential, error)
	UpdateData(ctx context.Context, id string, data map[string]any, expiresAt *time.Time) error
	UpdateLabel(ctx context.Context, id, label string) error
	DisableByPlugin(ctx context.Context, id, reason string) error
	EnableByPlugin(ctx context.Context, id string) error
	Park(ctx context.Context, id, scope string, ttl time.Duration, reason string) error
	Unpark(ctx context.Context, id, scope string) error
	Parks(ctx context.Context, id string) ([]Park, error)
	SetStatus(ctx context.Context, id string, status *Status) error
	Status(ctx context.Context, id string) (*Status, error)
	Billing(ctx context.Context, id string) (string, error)
	SetBilling(ctx context.Context, id, kind string) error
	SetMigratedVersion(ctx context.Context, id, version string) error
}

// ProviderDirectory reads and updates provider instances.
type ProviderDirectory interface {
	Get(ctx context.Context, providerID string) (*models.ProviderInstance, error)
	ListByType(ctx context.Context, typeKey string) ([]*models.ProviderInstance, error)
	SaveSettings(ctx context.Context, providerID string, settings map[string]any) error
	SetStatus(ctx context.Context, providerID string, status *Status) error
	SetMigrating(ctx context.Context, providerID string, migrating bool, failure string) error
	SetMigratedVersion(ctx context.Context, providerID, version string) error
}

// RouterSwitches are the provider config keys the router owns. Every
// other key of a provider config belongs to the plugin settings.
var RouterSwitches = map[string]bool{
	"proxy": true, "disable_failed_credentials": true, "models_auto_sync": true,
	"disable_failed_models": true, "test_imported_models": true, "sort_models": true,
	"allow_overage": true, "settings": true, "migrated_version": true, "status": true,
}

// ProviderSettings returns the plugin settings of a provider config.
func ProviderSettings(config map[string]any) map[string]any {
	if settings, ok := config["settings"].(map[string]any); ok {
		return settings
	}
	return map[string]any{}
}
