package router

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// videoPin is the peer offer that holds a video job.
func videoPin(job *models.VideoJob) network.Pin {
	return network.Pin{NetworkID: job.NetworkID, NodeID: job.NodeID, ShareID: job.ShareID}
}

// videoServer names who runs a video job, for the accounting.
func videoServer(job *models.VideoJob) accounting.Server {
	return accounting.Server{ProviderID: job.ProviderID, Model: job.BackendModel, Peer: job.NodeID != ""}
}

// reportCompletedVideo hands the amounts of a finished job to the accounting.
func reportCompletedVideo(ctx context.Context, job *models.VideoJob, response *models.VideoGenerationResponse) {
	completion := accounting.VideoCompletion{Server: videoServer(job), Seconds: job.Seconds}
	if response.Usage != nil {
		completion.CostUSD = response.Usage.Cost
	}
	accounting.ReportFrom(ctx).CompleteVideo(completion)
}

// runPinned runs one request on the peer offer that holds its state.
func runPinned[Response any](s *Service, ctx context.Context, pin network.Pin, peer peerLeg[Response]) (Response, error) {
	var result Response
	if s.network == nil {
		return result, &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "Router networks are not running."}
	}
	err := s.network.RunOn(ctx, pin, func(ctx context.Context, target network.Target) (network.Next, error) {
		output, next, err := peer(ctx, target)
		if err != nil {
			return next, err
		}
		result = output
		return network.Next{}, nil
	})
	return result, err
}

// grantDenies enforces grant provider/model rules for one model: routed
// requests (including virtual-model members, through the ctx snapshot) and
// stored records. A nil grant skips checks; denials map to the shared
// provider/model sentinels. An empty jobID omits the job key: only video
// polls carry a job.
func (s *Service) grantDenies(grant *models.Grant, model models.ModelId, jobID string) error {
	if grant == nil || model == "" {
		return nil
	}
	providerID, _, _ := model.Parse()
	if providerID != "" && !grant.Rules.AllowsProvider(providerID) {
		deny := fmt.Errorf("%w: %s", apierrors.ErrProviderNotAllowed, providerID)
		arguments := []any{
			"model", model.String(),
			grant.LogAttribute(),
			"reason", "provider_not_allowed",
			"error", deny,
		}
		if jobID != "" {
			arguments = append(arguments, "job", jobID)
		}
		s.warn("Denying request by access rules", arguments...)
		return deny
	}
	if !grant.Rules.Allows(model) {
		deny := fmt.Errorf("%w: %s", apierrors.ErrModelNotAllowed, model)
		arguments := []any{
			"model", model.String(),
			grant.LogAttribute(),
			"reason", "model_not_allowed",
			"error", deny,
		}
		if jobID != "" {
			arguments = append(arguments, "job", jobID)
		}
		s.warn("Denying request by access rules", arguments...)
		return deny
	}
	return nil
}

// submitVideoOne runs a single video submit pass. Lua plugins iterate
// internally; Go adapters receive the gated pool.
func (s *Service) submitVideoOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.VideoGenerationRequest) (*models.VideoGenerationResponse, string, error) {
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		submitter, ok := resolved.Go.(provider.VideoSubmitter)
		if !ok {
			return nil, "", fmt.Errorf("%w: virtual backend does not serve video generation", apierrors.ErrEndpointNotSupported)
		}
		s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
		response, err := submitter.SubmitVideo(ctx, credentials, request, resolved.Instance.Config)
		return response, "", err
	}
	if resolved.IsLua() {
		response, err := s.providerService.LuaService().SubmitVideo(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
		return response, "", err
	}
	generator, ok := resolved.Go.(provider.VideoGenerator)
	if !ok {
		return nil, "", fmt.Errorf("%w: provider %q does not support video generation", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := generator.SubmitVideo(ctx, credentials, request, resolved.Instance.Config)
	return response, "", err
}

// SubmitVideo routes a POST /v1/videos request in a single backend pass
// over the credential pool and persists the router-side job row mapping
// the local job ID to the upstream one.
func (s *Service) SubmitVideo(
	ctx context.Context,
	request *models.VideoGenerationRequest,
	grant *models.Grant,
) (*models.VideoGenerationResponse, error) {
	return s.submitVideo(ctx, request, grant, false)
}

func (s *Service) submitVideo(
	ctx context.Context,
	request *models.VideoGenerationRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.VideoGenerationResponse, error) {
	if s.videoJobsService == nil {
		err := fmt.Errorf("video generation unavailable: job store not wired")
		s.debugFailure("Rejecting video request without job store",
			"model", request.Model.String(), "endpoint", models.EndpointVideos,
			"reason", "store_not_wired", grant.LogAttribute(), "error", err)
		return nil, err
	}
	var previous *models.VideoJob
	if request.PreviousJobID != "" {
		prev, err := s.videoJobsService.Get(ctx, request.PreviousJobID)
		if err != nil {
			deny := &models.ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: fmt.Sprintf("unknown previous_job_id %q", request.PreviousJobID)}
			s.debug("Denying video request with unknown previous job",
				"model", request.Model.String(), "endpoint", models.EndpointVideos,
				"reason", "unknown_previous_job", grant.LogAttribute(),
				"job", request.PreviousJobID, "error", err)
			return nil, deny
		}
		if prev.UpstreamJobID == "" {
			deny := &models.ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: "previous job has no upstream id"}
			s.debug("Denying video request without upstream job",
				"model", request.Model.String(), "endpoint", models.EndpointVideos,
				"reason", "previous_job_missing_upstream", grant.LogAttribute(),
				"job", request.PreviousJobID)
			return nil, deny
		}
		if deny := s.grantDenies(grant, prev.Model, prev.ID); deny != nil {
			return nil, deny
		}
		continued := *request
		continued.PreviousJobID = prev.UpstreamJobID
		request = &continued
		previous = prev
	}
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointVideos)
	if err != nil {
		return nil, err
	}
	if previous != nil && previous.ProviderID != resolvedRequest.providerID {
		return nil, &models.ProviderError{
			StatusCode: 400,
			Code:       "invalid_request_error",
			Message:    "previous_job_id belongs to a different provider",
		}
	}
	resolved := resolvedRequest.resolved
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, _, err := s.submitVideoOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Video submit request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointVideos,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.VideoGenerator)
	if err := s.requireCapability(resolved, luaplugin.HandlerVideos, goSupported, fmt.Sprintf("provider %q does not support video generation", resolved.Instance.Name)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointVideos,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	// A job lives on the leg that took it: a continuation runs there, and
	// the pin sends later polls there too.
	var pin network.Pin
	var response *models.VideoGenerationResponse
	switch {
	case previous != nil && previous.NodeID != "":
		pin = network.Pin{NetworkID: previous.NetworkID, NodeID: previous.NodeID, ShareID: previous.ShareID}
		response, err = runPinned(s, ctx, pin, func(ctx context.Context, target network.Target) (*models.VideoGenerationResponse, network.Next, error) {
			return network.RemoteSubmitVideo(ctx, target, request)
		})
	case previous != nil:
		var allowed []string
		var credentials []*models.Credential
		ctx = withRequester(ctx, grant)
		allowed, credentials, err = s.gateCredentials(ctx, resolved, request.Model, grant)
		if err != nil {
			return nil, err
		}
		response, _, err = s.submitVideoOne(ctx, resolved, credentials, allowed, request)
		s.dropMissingModel(ctx, resolvedRequest.providerID, resolvedRequest.modelName, err)
	default:
		response, err = pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
			func(ctx context.Context, attempt BackendAttempt) (*models.VideoGenerationResponse, error) {
				output, _, err := s.submitVideoOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
				if err == nil {
					pin = network.Pin{}
				}
				return output, err
			},
			func(ctx context.Context, target network.Target) (*models.VideoGenerationResponse, network.Next, error) {
				output, next, err := network.RemoteSubmitVideo(ctx, target, request)
				if err == nil {
					pin = target.Pin()
				}
				return output, next, err
			})
	}
	if err != nil {
		s.debugFailure("Video submit request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointVideos,
			grant.LogAttribute(), "error", err)
		return nil, err
	}
	job := &models.VideoJob{
		ID:            models.NewVideoJobID(time.Now()),
		Model:         request.Model,
		BackendModel:  request.Model,
		ProviderID:    resolvedRequest.providerID,
		TypeKey:       resolved.Instance.TypeKey,
		UpstreamJobID: response.ID,
		Status:        response.Status,
		NetworkID:     pin.NetworkID,
		NodeID:        pin.NodeID,
		ShareID:       pin.ShareID,
		Seconds:       request.Duration,
	}
	accounting.ReportFrom(ctx).ServedBy(videoServer(job))
	if err := s.videoJobsService.Create(ctx, job); err != nil {
		s.debugFailure("Persisting video job fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointVideos,
			"operation", "submit_video", "job", job.ID, "detail", response.ID, "error", err)
		return nil, err
	}
	if response.Status == models.VideoStatusCompleted {
		reportCompletedVideo(ctx, job, response)
	}
	output := *response
	output.ID = job.ID
	output.PollingURL = "/v1/videos/" + job.ID
	return &output, nil
}

// pollVideoOne runs a single video status poll. Lua plugins iterate
// internally; Go adapters receive the gated pool.
func (s *Service) pollVideoOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, backendModel models.ModelId, upstreamJobID string) (*models.VideoGenerationResponse, string, error) {
	if resolved.IsLua() {
		response, err := s.providerService.LuaService().PollVideo(ctx, s.handlerMetadata(ctx, resolved, backendModel, allowed), backendModel, upstreamJobID)
		return response, "", err
	}
	generator, ok := resolved.Go.(provider.VideoGenerator)
	if !ok {
		return nil, "", fmt.Errorf("%w: provider %q does not support video generation", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, backendModel, len(credentials), allowed == nil)
	response, err := generator.PollVideo(ctx, credentials, backendModel, upstreamJobID, resolved.Instance.Config)
	return response, "", err
}

// PollVideo routes a GET /v1/videos/{jobId} request: the stored job row
// supplies the backend model and provider, the credential pool supplies
// fresh credentials for the upstream poll.
func (s *Service) PollVideo(
	ctx context.Context,
	jobID string,
	grant *models.Grant,
) (*models.VideoGenerationResponse, error) {
	if s.videoJobsService == nil {
		err := fmt.Errorf("video generation unavailable: job store not wired")
		s.debugFailure("Rejecting video poll without job store",
			"endpoint", models.EndpointVideos, "operation", "poll_video",
			"reason", "store_not_wired", grant.LogAttribute(),
			"job", jobID, "error", err)
		return nil, err
	}
	job, err := s.videoJobsService.Get(ctx, jobID)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored video job misses",
				"endpoint", models.EndpointVideos, "operation", "poll_video",
				grant.LogAttribute(), "job", jobID, "error", err)
		} else {
			s.debugFailure("Loading stored video job fails",
				"endpoint", models.EndpointVideos, "operation", "poll_video",
				grant.LogAttribute(), "job", jobID, "error", err)
		}
		return nil, err
	}
	if deny := s.grantDenies(grant, job.Model, job.ID); deny != nil {
		return nil, deny
	}
	ctx, resolvedRequest, err := s.resolveRequest(ctx, job.BackendModel, grant, false, models.EndpointVideos)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	var response *models.VideoGenerationResponse
	if job.NodeID != "" {
		response, err = runPinned(s, ctx, videoPin(job), func(ctx context.Context, target network.Target) (*models.VideoGenerationResponse, network.Next, error) {
			return network.RemotePollVideo(ctx, target, job.UpstreamJobID)
		})
	} else {
		ctx = withRequester(ctx, grant)
		allowed, credentials, gateErr := s.gateCredentials(ctx, resolved, job.BackendModel, grant)
		if gateErr != nil {
			return nil, gateErr
		}
		response, _, err = s.pollVideoOne(ctx, resolved, credentials, allowed, job.BackendModel, job.UpstreamJobID)
		s.dropMissingModel(ctx, resolvedRequest.providerID, resolvedRequest.modelName, err)
	}
	if err != nil {
		s.debugFailure("Video poll request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", job.BackendModel.String(), "endpoint", models.EndpointVideos,
			grant.LogAttribute(), "job", job.ID, "error", err)
		return nil, err
	}
	if response.Status != job.Status {
		changed, statusError := s.videoJobsService.SetStatus(ctx, job.ID, response.Status)
		if statusError != nil {
			s.debugFailure("Persisting video job status fails",
				"endpoint", models.EndpointVideos, "operation", "poll_video",
				"model", job.BackendModel.String(), "job", job.ID, "error", statusError)
		}
		if changed && response.Status == models.VideoStatusCompleted {
			reportCompletedVideo(ctx, job, response)
		}
	}
	output := *response
	output.ID = job.ID
	output.PollingURL = "/v1/videos/" + job.ID
	return &output, nil
}

// videoContentOne runs a single video asset download. Lua plugins iterate
// internally; Go adapters receive the gated pool.
func (s *Service) videoContentOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, backendModel models.ModelId, upstreamJobID string, index int) (*models.VideoContentResponse, string, error) {
	if resolved.IsLua() {
		response, err := s.providerService.LuaService().VideoContent(ctx, s.handlerMetadata(ctx, resolved, backendModel, allowed), backendModel, upstreamJobID, index)
		return response, "", err
	}
	generator, ok := resolved.Go.(provider.VideoGenerator)
	if !ok {
		return nil, "", fmt.Errorf("%w: provider %q does not support video generation", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, backendModel, len(credentials), allowed == nil)
	response, err := generator.VideoContent(ctx, credentials, backendModel, upstreamJobID, index, resolved.Instance.Config)
	return response, "", err
}

// VideoContent routes a GET /v1/videos/{jobId}/content request.
func (s *Service) VideoContent(
	ctx context.Context,
	jobID string,
	index int,
	grant *models.Grant,
) (*models.VideoContentResponse, error) {
	if s.videoJobsService == nil {
		err := fmt.Errorf("video generation unavailable: job store not wired")
		s.debugFailure("Rejecting video content without job store",
			"endpoint", models.EndpointVideos, "operation", "video_content",
			"reason", "store_not_wired", grant.LogAttribute(),
			"job", jobID, "error", err)
		return nil, err
	}
	job, err := s.videoJobsService.Get(ctx, jobID)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored video job misses",
				"endpoint", models.EndpointVideos, "operation", "video_content",
				grant.LogAttribute(), "job", jobID, "error", err)
		} else {
			s.debugFailure("Loading stored video job fails",
				"endpoint", models.EndpointVideos, "operation", "video_content",
				grant.LogAttribute(), "job", jobID, "error", err)
		}
		return nil, err
	}
	if deny := s.grantDenies(grant, job.Model, job.ID); deny != nil {
		return nil, deny
	}
	ctx, resolvedRequest, err := s.resolveRequest(ctx, job.BackendModel, grant, false, models.EndpointVideos)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	var response *models.VideoContentResponse
	if job.NodeID != "" {
		response, err = runPinned(s, ctx, videoPin(job), func(ctx context.Context, target network.Target) (*models.VideoContentResponse, network.Next, error) {
			return network.RemoteVideoContent(ctx, target, job.UpstreamJobID, index)
		})
	} else {
		ctx = withRequester(ctx, grant)
		allowed, credentials, gateErr := s.gateCredentials(ctx, resolved, job.BackendModel, grant)
		if gateErr != nil {
			return nil, gateErr
		}
		response, _, err = s.videoContentOne(ctx, resolved, credentials, allowed, job.BackendModel, job.UpstreamJobID, index)
		s.dropMissingModel(ctx, resolvedRequest.providerID, resolvedRequest.modelName, err)
	}
	if err != nil {
		s.debugFailure("Video content request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", job.BackendModel.String(), "endpoint", models.EndpointVideos,
			grant.LogAttribute(), "job", job.ID, "error", err)
		return nil, err
	}
	if response.ContentType == "" {
		response.ContentType = models.VideoContentType("")
	}
	return response, nil
}
