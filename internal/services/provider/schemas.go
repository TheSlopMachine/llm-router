package provider

import (
	"errors"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// IsTypeAvailable reports whether a backend serves typeKey right now:
// a built-in Go adapter or a currently registered Lua plugin type.
// Rows of a disabled plugin stay in the database so enabling the plugin
// restores them, but the dashboard hides them.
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

// SupportsAuthFlow reports whether a type offers a multi-step auth wizard.
func (s *GormService) SupportsAuthFlow(typeKey string) bool {
	if _, ok := s.GoAdapterFor(typeKey); ok {
		return false
	}
	if s.luaService == nil {
		return false
	}
	return s.luaService.HasHandler(typeKey, "auth_initiate")
}

// ConfigSchema returns the config UI tree for a type key.
// Go types serve static trees; Lua types delegate to config_schema.
// ErrHandlerNotFound-equivalent (nil, nil) means "raw JSON fallback".
func (s *GormService) ConfigSchema(typeKey, locale string) ([]*models.UINode, error) {
	if typeKey == TypeCustom {
		return []*models.UINode{
			{Type: "text", Text: "OpenAI-compatible endpoint details."},
			{Type: "input", Name: "base_url", Label: "Base URL", Required: true, Placeholder: "https://api.example.com/v1"},
		}, nil
	}
	if typeKey == TypeVirtual || typeKey == TypeNetwork {
		return nil, nil
	}
	if s.luaService == nil {
		return nil, fmt.Errorf("no plugin service wired")
	}
	nodes, err := s.luaService.Schema(typeKey, "config_schema", locale)
	if err != nil {
		if errors.Is(err, luaplugin.ErrHandlerNotFound) {
			if s.logger != nil {
				s.logger.Debug("Provider schema falls back", "type", typeKey, "reason", "config_schema")
			}
			return nil, nil
		}
		return nil, err
	}
	return nodes, nil
}

// CredentialSchema returns the credential UI tree for a type key.
func (s *GormService) CredentialSchema(typeKey, locale string) ([]*models.UINode, error) {
	if typeKey == TypeCustom {
		return []*models.UINode{
			{Type: "text", Text: "Enter the API key for this provider."},
			{Type: "input", Name: "api_key", InputType: "password", Label: "API Key", Required: true},
			{Type: "button", Text: "Save", FormAction: "submit"},
		}, nil
	}
	if typeKey == TypeNetwork {
		return nil, nil
	}
	if typeKey == TypeVirtual {
		return []*models.UINode{
			{Type: "text", Text: "Bind this credential to a virtual model."},
			{Type: "input", Name: "agent_id", Label: "Virtual model ID", Required: true},
			{Type: "button", Text: "Save", FormAction: "submit"},
		}, nil
	}
	if s.luaService == nil {
		return nil, fmt.Errorf("no plugin service wired")
	}
	nodes, err := s.luaService.Schema(typeKey, "credential_schema", locale)
	if err != nil {
		if errors.Is(err, luaplugin.ErrHandlerNotFound) {
			if s.logger != nil {
				s.logger.Debug("Provider schema falls back", "type", typeKey, "reason", "credential_schema")
			}
			return nil, nil
		}
		return nil, err
	}
	return nodes, nil
}

// SettingsSchema returns the plugin settings UI tree for a type key.
// Nil means the plugin declares no settings section.
func (s *GormService) SettingsSchema(typeKey, locale string) ([]*models.UINode, error) {
	if typeKey == TypeCustom || typeKey == TypeVirtual || typeKey == TypeNetwork {
		return nil, nil
	}
	if s.luaService == nil {
		return nil, fmt.Errorf("no plugin service wired")
	}
	nodes, err := s.luaService.Schema(typeKey, "settings_schema", locale)
	if err != nil {
		if errors.Is(err, luaplugin.ErrHandlerNotFound) {
			if s.logger != nil {
				s.logger.Debug("Provider schema falls back", "type", typeKey, "reason", "settings_schema")
			}
			return nil, nil
		}
		return nil, err
	}
	return nodes, nil
}

// ProxySchema returns the extra proxy settings UI tree for a type key.
// Nil means the plugin declares no proxy surface.
func (s *GormService) ProxySchema(typeKey, locale string) ([]*models.UINode, error) {
	if typeKey == TypeCustom || typeKey == TypeVirtual || typeKey == TypeNetwork {
		return nil, nil
	}
	if s.luaService == nil {
		return nil, fmt.Errorf("no plugin service wired")
	}
	nodes, err := s.luaService.Schema(typeKey, "proxy_schema", locale)
	if err != nil {
		if errors.Is(err, luaplugin.ErrHandlerNotFound) {
			if s.logger != nil {
				s.logger.Debug("Provider schema falls back", "type", typeKey, "reason", "proxy_schema")
			}
			return nil, nil
		}
		return nil, err
	}
	return nodes, nil
}

// CredentialsEnabled reports whether a type serves the credential table:
// a credential_schema table or an auth flow is present.
func (s *GormService) CredentialsEnabled(typeKey string) bool {
	if typeKey == TypeCustom {
		return true
	}
	if typeKey == TypeVirtual || typeKey == TypeNetwork {
		return false
	}
	if s.luaService == nil {
		return false
	}
	return s.luaService.CredentialsEnabled(typeKey)
}

// ProxiesEnabled reports whether a type serves proxy settings.
func (s *GormService) ProxiesEnabled(typeKey string) bool {
	if typeKey == TypeCustom {
		return true
	}
	if typeKey == TypeVirtual || typeKey == TypeNetwork {
		return false
	}
	if s.luaService == nil {
		return false
	}
	return s.luaService.ProxiesEnabled(typeKey)
}

// ProxyHints returns the static proxy routing preferences declared by typeKey.
func (s *GormService) ProxyHints(typeKey string) models.ProviderProxyHints {
	if typeKey == TypeCustom || typeKey == TypeVirtual || typeKey == TypeNetwork || s.luaService == nil {
		return models.ProviderProxyHints{}
	}
	return s.luaService.ProxyHints(typeKey)
}

// JobSpecs returns the stored job schedules for a type key.
func (s *GormService) JobSpecs(typeKey string) map[string]luaplugin.JobSpec {
	if s.luaService == nil {
		return nil
	}
	return s.luaService.Jobs(typeKey)
}
