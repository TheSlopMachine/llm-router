package router

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// PeerCapacity is the network side of a pool: the offers of peers under a
// provider id and the dispatch over them. network.Service implements it.
type PeerCapacity interface {
	// Offered reports whether a peer offers a model of a provider now.
	Offered(providerID, modelName string) bool
	// Run runs a request on the local leg, when given, and the peer offers.
	Run(ctx context.Context, providerID, modelName string, local *network.LocalLeg, attempt network.AttemptFunc) error
	// RunOn runs a request on one pinned peer offer.
	RunOn(ctx context.Context, pin network.Pin, attempt network.AttemptFunc) error
	// UsableKeys lists the ids of the keys that can take a request now.
	UsableKeys(ctx context.Context, credentials []*models.Credential) ([]string, error)
}

// SetNetwork wires the peers that add capacity to every provider id they
// offer (called once from server.New).
func (s *Service) SetNetwork(peers PeerCapacity) {
	s.network = peers
}

// servesLocally reports whether this router's own provider serves a model:
// its cached list names it, an admin override adds it, or the list is not
// cached yet. A model only peers offer has no local leg.
func (s *Service) servesLocally(ctx context.Context, providerID, modelName string) (bool, error) {
	cached := s.modelInfoService.PeekModelInfos(ctx, providerID)
	if len(cached) == 0 {
		return true, nil
	}
	for _, info := range cached {
		if info.Name == modelName {
			return true, nil
		}
	}
	override, err := s.modelInfoService.GetOverride(ctx, providerID, modelName)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return override.Custom, nil
}

// localLeg runs one request on this router's own keys.
type localLeg[Response any] func(ctx context.Context, attempt BackendAttempt) (Response, error)

// peerLeg runs one request on one peer offer.
type peerLeg[Response any] func(ctx context.Context, target network.Target) (Response, network.Next, error)

// pooled runs one request on the pool of its provider model: this router's
// own keys and the offers network peers make under the same provider id,
// ranked by free capacity, each tried at most once.
//
// A request that already runs for a network uses the local leg only: only
// the router that received the client request pools. Without peer offers
// the request takes the local path unchanged. committed reports a stream
// that already passed bytes to the client; the pool then stops at the
// first failure.
func pooled[Response any](s *Service, ctx context.Context, resolution resolvedRequest, model models.ModelId, grant *models.Grant, committed func() bool, local localLeg[Response], peer peerLeg[Response]) (Response, error) {
	var zero Response
	ctx = withRequester(ctx, grant)
	instance := resolution.resolved.Instance
	networkBacked := instance.TypeKey == provider.TypeNetwork
	runLocal := func(ctx context.Context, attempt BackendAttempt) (Response, error) {
		output, err := local(ctx, attempt)
		s.suspectModel(ctx, resolution, err)
		s.dropMissingModel(ctx, resolution.providerID, resolution.modelName, err)
		if err == nil {
			accounting.ReportFrom(ctx).ServedBy(accounting.Server{ProviderID: resolution.providerID, Model: model})
		}
		return output, err
	}
	peers := s.network != nil && !requestsource.RunsForNetwork(ctx) && s.network.Offered(resolution.providerID, resolution.modelName)
	if !peers {
		if networkBacked {
			return zero, &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeModelUnavailable, Message: fmt.Sprintf("No node offers %s.", model)}
		}
		allowed, credentials, err := s.gateCredentials(ctx, resolution.resolved, model, grant)
		if err != nil {
			return zero, err
		}
		return runLocal(ctx, BackendAttempt{Resolved: resolution.resolved, Creds: credentials, Allowed: allowed})
	}
	var leg *network.LocalLeg
	var attempt BackendAttempt
	servesLocally := false
	if !networkBacked {
		var err error
		servesLocally, err = s.servesLocally(ctx, resolution.providerID, resolution.modelName)
		if err != nil {
			return zero, err
		}
	}
	if servesLocally {
		allowed, credentials, err := s.gateCredentials(ctx, resolution.resolved, model, grant)
		if err != nil {
			s.debug("Pooling without local keys",
				"provider_id", resolution.providerID, "model", model.String(),
				"reason", "local_gate_failed", grant.LogAttribute(), "error", err)
		} else {
			leg = &network.LocalLeg{Weight: 1}
			if allowed != nil {
				keys, err := s.network.UsableKeys(ctx, credentials)
				if err != nil {
					return zero, err
				}
				leg.Weight, leg.Credentials = len(keys), keys
			}
			attempt = BackendAttempt{Resolved: resolution.resolved, Creds: credentials, Allowed: allowed}
		}
	}
	var result Response
	err := s.network.Run(ctx, resolution.providerID, resolution.modelName, leg, func(ctx context.Context, target network.Target) (network.Next, error) {
		if target.Local {
			output, err := runLocal(ctx, attempt)
			if err != nil {
				if committed != nil && committed() {
					return network.Next{}, err
				}
				return network.Classify(err), err
			}
			result = output
			return network.Next{}, nil
		}
		output, next, err := peer(ctx, target)
		if err != nil {
			return next, err
		}
		s.debug("Routing request to network peer",
			"provider_id", resolution.providerID, "model", model.String(),
			"network_id", target.NetworkID, "peer_node_id", target.NodeID, grant.LogAttribute())
		accounting.ReportFrom(ctx).ServedBy(accounting.Server{ProviderID: resolution.providerID, Model: model, Peer: true})
		result = output
		return network.Next{}, nil
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}
