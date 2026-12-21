package provider

import (
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// IsTypeAvailable reports whether a backend serves typeKey right now: a
// built-in Go adapter or a registered plugin provider key. Rows of a
// disabled plugin stay in the database so enabling the plugin restores
// them, but the dashboard hides them.
func (s *GormService) IsTypeAvailable(typeKey string) bool {
	if _, ok := s.GoAdapterFor(typeKey); ok {
		return true
	}
	if s.luaService == nil {
		return false
	}
	_, err := s.luaService.Lookup(typeKey)
	return err == nil
}

// CredentialsEnabled reports whether a type uses credentials.
func (s *GormService) CredentialsEnabled(typeKey string) bool {
	if typeKey == TypeCustom {
		return true
	}
	if typeKey == TypeVirtual || typeKey == TypeNetwork || s.luaService == nil {
		return false
	}
	return s.luaService.CredentialsEnabled(typeKey)
}

// CredentialsRenewable reports whether a type renews lapsed tokens, so its
// credentials stay usable past ExpiresAt.
func (s *GormService) CredentialsRenewable(typeKey string) bool {
	if typeKey == TypeCustom || typeKey == TypeVirtual || typeKey == TypeNetwork || s.luaService == nil {
		return false
	}
	return s.luaService.CredentialsRenewable(typeKey)
}

// ProxiesEnabled reports whether a type shows the proxy switch.
func (s *GormService) ProxiesEnabled(typeKey string) bool {
	if typeKey == TypeCustom {
		return true
	}
	if typeKey == TypeVirtual || typeKey == TypeNetwork || s.luaService == nil {
		return false
	}
	return s.luaService.ProxiesEnabled(typeKey)
}

// ProxyHints returns the proxy routing defaults a type declares.
func (s *GormService) ProxyHints(typeKey string) models.ProviderProxyHints {
	if typeKey == TypeCustom || typeKey == TypeVirtual || typeKey == TypeNetwork || s.luaService == nil {
		return models.ProviderProxyHints{}
	}
	return s.luaService.ProxyHints(typeKey)
}

// JobSpecs returns the job schedules of a type key.
func (s *GormService) JobSpecs(typeKey string) map[string]luaplugin.JobDescriptor {
	if s.luaService == nil {
		return nil
	}
	return s.luaService.Jobs(typeKey)
}
