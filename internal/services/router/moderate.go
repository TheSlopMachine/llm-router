package router

import (
	"context"
	"errors"
	"fmt"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// moderateOne runs a single moderation pass. Lua plugins iterate
// internally; Go adapters receive the gated pool.
func (s *Service) moderateOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.ModerationRequest) (*models.ModerationResponse, error) {
	if resolved.IsLua() {
		response, err := s.providerService.LuaService().Moderate(ctx, s.handlerMetadata(resolved, request.Model, allowed), request)
		if errors.Is(err, luaplugin.ErrHandlerNotFound) {
			return nil, fmt.Errorf("%w: provider %q has no moderate handler", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
		}
		return response, err
	}
	moderator, ok := resolved.Go.(provider.Moderator)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not support moderations", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := moderator.Moderate(ctx, credentials, request, resolved.Instance.Config)
	return response, err
}

// Moderate routes a POST /v1/moderations request in a single backend pass
// over the credential pool.
func (s *Service) Moderate(
	ctx context.Context,
	request *models.ModerationRequest,
	grant *models.Grant,
) (*models.ModerationResponse, error) {
	return s.moderate(ctx, request, grant, false)
}

func (s *Service) moderate(
	ctx context.Context,
	request *models.ModerationRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.ModerationResponse, error) {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointChatCompletions)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.moderateOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Moderation request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointModerations,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.Moderator)
	if err := s.requireCapability(resolved, "moderate", goSupported, fmt.Sprintf("provider %q does not support moderations", resolved.Instance.Name)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointModerations,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.ModerationResponse, error) {
			return s.moderateOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
		},
		func(ctx context.Context, target network.Target) (*models.ModerationResponse, network.Next, error) {
			return network.RemoteModerate(ctx, target, request)
		})
	if err != nil {
		s.debugFailure("Moderation request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointModerations,
			grant.LogAttribute(), "error", err)
	}
	return response, err
}
