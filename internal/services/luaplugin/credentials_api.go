package luaplugin

import (
	"context"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// credentialCall runs body with the services of a view, for credential
// writes that come from the dashboard or the API.
func (s *Service) credentialCall(ctx context.Context, instance *models.ProviderInstance, body func(inv *invocation) error) error {
	pluginRecord, _, err := s.ProviderDescriptor(instance.TypeKey)
	if err != nil {
		return err
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindView, timeout: viewTimeout}, body)
}

// ValidateCredentialData runs credentials.validate and returns the data to
// store.
func (s *Service) ValidateCredentialData(ctx context.Context, instance *models.ProviderInstance, data map[string]any) (map[string]any, error) {
	var validated map[string]any
	err := s.credentialCall(ctx, instance, func(inv *invocation) error {
		result, err := inv.validateData(data)
		validated = result
		return err
	})
	return validated, err
}

// CreateCredential validates and stores a credential, then runs on_create.
func (s *Service) CreateCredential(ctx context.Context, instance *models.ProviderInstance, label string, data map[string]any) (*models.Credential, error) {
	var created *models.Credential
	err := s.credentialCall(ctx, instance, func(inv *invocation) error {
		if inv.provider.Credentials == nil {
			return ErrEndpointNotSupported
		}
		result, err := inv.createCredential(data, label, nil)
		created = result
		return err
	})
	return created, err
}

// UpdateCredentialData replaces the data of a credential: validate, save,
// then on_update in the background.
func (s *Service) UpdateCredentialData(ctx context.Context, instance *models.ProviderInstance, credential *models.Credential, data map[string]any) error {
	return s.credentialCall(ctx, instance, func(inv *invocation) error {
		_, err := inv.saveCredentialData(credential, data, nil)
		return err
	})
}
