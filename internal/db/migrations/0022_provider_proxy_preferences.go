// Provider proxy preferences owns migration version 19 of the durable database.
//
// Version 19 adds provider_instances.proxy_countries, proxy_fallback, and
// proxy_sticky_ttl_seconds so provider proxy routing preferences persist
// uniformly across Lua, custom, and Docker providers.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type providerProxyPreferencesSnapshot struct {
	ProxyCountries        []string `gorm:"column:proxy_countries;serializer:json"`
	ProxyFallback         string   `gorm:"column:proxy_fallback;not null;default:''"`
	ProxyStickyTTLSeconds int      `gorm:"column:proxy_sticky_ttl_seconds;not null;default:0"`
}

// TableName pins the provider instances table name.
func (providerProxyPreferencesSnapshot) TableName() string {
	return "provider_instances"
}

func upProviderProxyPreferences(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&providerProxyPreferencesSnapshot{}, "proxy_countries") {
		if err := migrator.AddColumn(&providerProxyPreferencesSnapshot{}, "ProxyCountries"); err != nil {
			return fmt.Errorf("add provider_instances.proxy_countries: %w", err)
		}
	}
	if !migrator.HasColumn(&providerProxyPreferencesSnapshot{}, "proxy_fallback") {
		if err := migrator.AddColumn(&providerProxyPreferencesSnapshot{}, "ProxyFallback"); err != nil {
			return fmt.Errorf("add provider_instances.proxy_fallback: %w", err)
		}
	}
	if !migrator.HasColumn(&providerProxyPreferencesSnapshot{}, "proxy_sticky_ttl_seconds") {
		if err := migrator.AddColumn(&providerProxyPreferencesSnapshot{}, "ProxyStickyTTLSeconds"); err != nil {
			return fmt.Errorf("add provider_instances.proxy_sticky_ttl_seconds: %w", err)
		}
	}
	return nil
}
