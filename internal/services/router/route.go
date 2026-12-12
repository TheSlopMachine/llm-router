package router

import (
	"context"
	"errors"
	"fmt"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// resolvedRequest is the endpoint-independent resolution of a routed request:
// token snapshot, ModelId parse, provider resolve, disabled gate,
// model-override gate and endpoint gate. Endpoint-specific capability
// checks, credential loading and backend invocation stay with the caller.
type resolvedRequest struct {
	providerID string
	modelName  string
	resolved   *provider.Resolved
}

// resolveRequest runs the shared routing pipeline for one request model.
func (s *Service) resolveRequest(ctx context.Context, model models.ModelId, grant *models.Grant, allowDisabled bool, endpoint string) (context.Context, resolvedRequest, error) {
	var resolution resolvedRequest
	ctx = withOuterGrant(ctx, grant)
	// The edge already checked the outer model. Virtual-model members
	// re-enter with a nil grant and inherit the outer rules from ctx; a member
	// reached through a granted virtual model passes the model gate, since
	// the grant covers the members it routes to.
	if viaVirtualGrant(ctx) {
		s.debug("Allowing virtual model member by grant",
			"model", model.String(), "endpoint", endpoint, grant.LogAttribute())
	} else if err := s.grantDenies(effectiveGrant(ctx, grant), model, ""); err != nil {
		return ctx, resolution, err
	}
	providerID, modelName, err := model.Parse()
	if err != nil {
		s.debug("Denying request with invalid model identifier",
			"model", model.String(), "endpoint", endpoint,
			"reason", "invalid_model_id", grant.LogAttribute(), "error", err)
		return ctx, resolution, fmt.Errorf("invalid model id: %w", err)
	}
	resolved, err := provider.Resolve(s.providerService, ctx, providerID)
	if err != nil {
		if errors.Is(err, luaplugin.ErrPluginDisabled) {
			s.warn("Denying request for disabled plugin",
				"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
				"reason", "provider_disabled", grant.LogAttribute(), "error", err)
			return ctx, resolution, fmt.Errorf("%w: %s", apierrors.ErrProviderDisabled, providerID)
		}
		s.debug("Denying request for unknown provider",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			"reason", "provider_not_found", grant.LogAttribute(), "error", err)
		return ctx, resolution, fmt.Errorf("%w: %s", apierrors.ErrProviderNotFound, providerID)
	}
	// A request that already runs for a network never enters one again,
	// whatever its grant or a virtual model allows: only the node that
	// received the client request routes into a network.
	if resolved.Instance.TypeKey == provider.TypeNetwork && requestsource.RunsForNetwork(ctx) {
		s.warn("Denying network reentry",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			"reason", "network_reentry", grant.LogAttribute())
		return ctx, resolution, fmt.Errorf("%w: %s", apierrors.ErrNetworkReentry, providerID)
	}
	if resolved.Instance.Disabled {
		s.warn("Denying request for disabled provider",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			"reason", "provider_disabled", grant.LogAttribute())
		return ctx, resolution, fmt.Errorf("%w: %s", apierrors.ErrProviderDisabled, providerID)
	}
	if err := s.requireModelEnabled(ctx, providerID, modelName, model, allowDisabled); err != nil {
		reason := "model_gate_failed"
		if errors.Is(err, apierrors.ErrModelDisabled) {
			reason = "model_disabled"
		}
		s.warn("Denying request for disabled model",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			"reason", reason, grant.LogAttribute(), "error", err)
		return ctx, resolution, err
	}
	// A virtual model card declares no endpoints of its own. Each member call
	// runs this gate against the member's card instead.
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		s.debug("Skipping endpoint gate for virtual model",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			grant.LogAttribute())
	} else if err := s.checkEndpoint(ctx, providerID, modelName, endpoint); err != nil {
		s.debug("Denying request for unsupported endpoint",
			"provider_id", providerID, "model", model.String(), "endpoint", endpoint,
			"reason", "endpoint_not_supported", grant.LogAttribute(), "error", err)
		return ctx, resolution, err
	}
	resolution = resolvedRequest{providerID: providerID, modelName: modelName, resolved: resolved}
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		ctx = withVirtualGrant(ctx)
	}
	return ctx, resolution, nil
}
