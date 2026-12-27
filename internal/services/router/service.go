// Package router implements the Router Service.
//
// Responsibilities:
//   - Resolving a ModelId to the correct Provider
//   - Enforcing router-token credential rules as an allow-list for plugins
//   - Single-pass delegation to Lua plugins or built-in Go adapters
package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/batches"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/responses"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
)

// Service routes validated API requests to the appropriate provider.
type Service struct {
	providerService   *provider.GormService
	credentialService *credential.GormService
	modelInfoService  *modelinfo.GormService
	videoJobsService  *videojobs.Service
	responseService   *responses.GormService
	batchService      *batches.SQLiteService
	// network adds the capacity of network peers to every provider id they
	// offer. Nil keeps routing local.
	network PeerCapacity
	// modelVerifier checks the local models client requests fail on. Nil
	// skips the check.
	modelVerifier ModelVerifier
	// dialogueTracker pins stateless /v1 conversations to a stable session id
	// using canonical message prefix hashes. Nil disables fingerprinting.
	dialogueTracker *dialogue.Tracker
	// accounting records model probes (test_model) in metrics, budgets and meters.
	// Nil skips probe accounting (used in isolated unit tests).
	accounting ProbeAccounting
	logger     *slog.Logger
}

// ProbeAccounting records one finished model probe in metrics, budgets and meters.
type ProbeAccounting interface {
	Record(ctx context.Context, event models.MetricEvent, usage *models.ChatCompletionUsage)
}

// SetAccounting wires probe accounting onto TestModel (called once from server.New).
func (s *Service) SetAccounting(recorder ProbeAccounting) {
	s.accounting = recorder
}

// ModelVerifier checks a model that a client request failed on. The
// maintenance service implements it; the interface lives here so the call
// direction never cycles.
type ModelVerifier interface {
	SuspectModel(providerID, modelName, endpoint string)
}

// SetModelVerifier wires the check of failing models (called once from
// server.New).
func (s *Service) SetModelVerifier(verifier ModelVerifier) {
	s.modelVerifier = verifier
}

// SetDialogueTracker wires dialogue fingerprinting onto outer chat requests
// (called once from server.New).
func (s *Service) SetDialogueTracker(tracker *dialogue.Tracker) {
	s.dialogueTracker = tracker
}

func (s *Service) acquireDialogueSession(ctx context.Context, request *models.ChatCompletionRequest, allowDisabled bool) (context.Context, *dialogue.Session) {
	if allowDisabled || s.dialogueTracker == nil || dialogue.SessionFromContext(ctx) != nil {
		return ctx, nil
	}
	clientSessionID := request.ClientSessionID
	if clientSessionID == "" {
		clientSessionID = dialogue.ClientSessionIDFromContext(ctx)
	}
	session := s.dialogueTracker.Acquire(ctx, clientSessionID, request.Messages)
	return dialogue.WithSession(ctx, session), session
}

// New constructs a new router Service. videoJobsService may be nil (video
// submits fail closed). responseService and batchService may be nil
// (responses/batches fail closed). Production always wires all of them.
func New(providerService *provider.GormService, credentialService *credential.GormService, modelInfoService *modelinfo.GormService, videoJobsService *videojobs.Service, responseService *responses.GormService, batchService *batches.SQLiteService, logger *slog.Logger) *Service {
	return &Service{
		providerService:   providerService,
		credentialService: credentialService,
		modelInfoService:  modelInfoService,
		videoJobsService:  videoJobsService,
		responseService:   responseService,
		batchService:      batchService,
		logger:            logger,
	}
}

// debug logs a flow event. A nil logger stays silent: services without one
// skip diagnostics instead of failing.
func (s *Service) debug(message string, arguments ...any) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Debug(message, arguments...)
}

// info logs routing progress. A nil logger stays silent.
func (s *Service) info(message string, arguments ...any) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Info(message, arguments...)
}

// warn logs a handled failure. A nil logger stays silent.
func (s *Service) warn(message string, arguments ...any) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Warn(message, arguments...)
}

// debugFailure logs a failure the method returns to its caller. The caller
// logs it at the level its handling implies. A nil logger stays silent.
func (s *Service) debugFailure(message string, arguments ...any) {
	s.debug(message, arguments...)
}

// outerGrantCtxKey carries the outer request's grant across re-entrant
// router calls (virtual-model fan-out). The virtual adapter forwards ctx
// untouched, so inner member calls inherit the same rules instead of
// running unrestricted on a nil grant.
type outerGrantCtxKey struct{}

// withOuterGrant snapshots an explicit request grant into ctx. A nil grant
// with no snapshot already present stays unrestricted (admin probes).
func withOuterGrant(ctx context.Context, grant *models.Grant) context.Context {
	if grant == nil {
		return ctx
	}
	snapshot := *grant
	return context.WithValue(ctx, outerGrantCtxKey{}, &snapshot)
}

// virtualGrantCtxKey marks routing steps reached through a virtual model
// the token allows. A virtual model grant covers its members when they are
// called through it: member calls skip the model gate, and member providers
// the token does not allow use every credential. Members stay closed to
// direct calls.
type virtualGrantCtxKey struct{}

func withVirtualGrant(ctx context.Context) context.Context {
	return context.WithValue(ctx, virtualGrantCtxKey{}, true)
}

func viaVirtualGrant(ctx context.Context) bool {
	granted, _ := ctx.Value(virtualGrantCtxKey{}).(bool)
	return granted
}

// effectiveGrant resolves the access policy for a routing step: the
// explicit grant wins, otherwise the outer snapshot from ctx applies,
// otherwise the call is unrestricted.
func effectiveGrant(ctx context.Context, grant *models.Grant) *models.Grant {
	if grant != nil {
		return grant
	}
	if outer, ok := ctx.Value(outerGrantCtxKey{}).(*models.Grant); ok && outer != nil {
		return outer
	}
	return nil
}

// requesterCtxKey carries the id of the token behind a request.
type requesterCtxKey struct{}

// withRequester notes the token behind a request, for the plugin's
// ctx.route. Calls without a token keep what ctx already carries.
func withRequester(ctx context.Context, grant *models.Grant) context.Context {
	tokenID := effectiveGrant(ctx, grant).TokenID()
	if tokenID == "" {
		return ctx
	}
	return context.WithValue(ctx, requesterCtxKey{}, tokenID)
}

// filterCredentials filters the credential list according to grant rules.
// A nil grant means no restriction (admin probes and other internal calls
// running outside any request snapshot). Provider-scoped rules evaluate
// against providerID; the legacy flat credential list is provider-blind.
func (s *Service) filterCredentials(providerID string, credentials []*models.Credential, grant *models.Grant) []*models.Credential {
	if grant == nil || grant.Rules.AllowAllCredentials {
		return credentials
	}
	output := make([]*models.Credential, 0, len(credentials))
	for _, credential := range credentials {
		if grant.Rules.AllowsCredential(providerID, credential.ID) {
			output = append(output, credential)
		}
	}
	if len(output) > 0 && len(output) < len(credentials) {
		s.debug("Filtering credentials trims pool",
			"provider_id", providerID, "count", len(output), "total", len(credentials))
	}
	return output
}

// BackendAttempt groups one backend pass inputs. Resolved identifies the
// backend; Creds carries the gated pool; Allowed carries the token
// allow-list plugins may use (nil means unrestricted).
type BackendAttempt struct {
	Resolved *provider.Resolved
	Creds    []*models.Credential
	Allowed  []string
}

func (s *Service) completeOne(ctx context.Context, attempt BackendAttempt, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
	resolved := attempt.Resolved
	allowed := attempt.Allowed
	credentials := attempt.Creds
	if resolved.IsLua() {
		return s.providerService.LuaService().Complete(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	return resolved.Go.Complete(ctx, credentials, request, resolved.Instance.Config)
}

func (s *Service) completeStreamOne(ctx context.Context, attempt BackendAttempt, request *models.ChatCompletionRequest, w io.Writer) error {
	resolved := attempt.Resolved
	if resolved.IsLua() {
		return s.providerService.LuaService().CompleteStream(ctx, s.handlerMetadata(ctx, resolved, request.Model, attempt.Allowed), request, w)
	}
	s.logBuiltInBackend(resolved, request.Model, len(attempt.Creds), attempt.Allowed == nil)
	return resolved.Go.CompleteStream(ctx, attempt.Creds, request, w, resolved.Instance.Config)
}

// handlerMetadata builds the handler identity for one routed request: the provider
// instance and type serving it, the requested model, the provider config,
// and the token allow-list of credential IDs the plugin may use.
// A nil allow-list means unrestricted (admin probes).
func (s *Service) handlerMetadata(ctx context.Context, resolved *provider.Resolved, model models.ModelId, allowed []string) luaplugin.HandlerMeta {
	if resolved == nil || resolved.Instance == nil {
		return luaplugin.HandlerMeta{Model: model, AllowedCredentials: allowed}
	}
	origin := "local"
	if requestsource.RunsForNetwork(ctx) {
		origin = "network"
	}
	tokenID, _ := ctx.Value(requesterCtxKey{}).(string)
	metadata := luaplugin.HandlerMeta{
		ProviderID:         resolved.Instance.ID,
		TypeKey:            resolved.Instance.TypeKey,
		Model:              model,
		ProviderConfig:     resolved.Instance.Config,
		AllowedCredentials: allowed,
		Traffic:            true,
		TokenID:            tokenID,
		Origin:             origin,
		Record: func(used luaplugin.RequestRecord) {
			accounting.ReportFrom(ctx).Use(resolved.Instance.ID, model, used)
		},
	}
	arguments := []any{
		"provider_id", resolved.Instance.ID,
		"type", resolved.Instance.TypeKey,
		"model", model.String(),
		"count", len(allowed),
	}
	if allowed == nil {
		arguments = append(arguments, "reason", "unrestricted")
	}
	s.debug("Routing request to plugin backend", arguments...)
	return metadata
}

// logBuiltInBackend records the backend choice for Go adapters, mirroring
// the plugin-backend info logged by handlerMetadata.
func (s *Service) logBuiltInBackend(resolved *provider.Resolved, model models.ModelId, count int, unrestricted bool) {
	if resolved == nil || resolved.Instance == nil {
		return
	}
	arguments := []any{
		"provider_id", resolved.Instance.ID,
		"type", resolved.Instance.TypeKey,
		"model", model.String(),
		"count", count,
	}
	if unrestricted {
		arguments = append(arguments, "reason", "unrestricted")
	}
	s.debug("Routing request to built-in backend", arguments...)
}

// gateCredentials resolves the grant allow-list of credential IDs for one
// routed request. Types that serve no credentials (keyless plugins, virtual,
// network) skip the gate: nil means unrestricted and no credentials are
// required. Otherwise unavailable pools deny with NoCredential; grant rules
// filtering out every credential deny with CredentialNotAllowed. A nil
// grant means unrestricted: every available credential ID is allowed.
func (s *Service) gateCredentials(ctx context.Context, resolved *provider.Resolved, model models.ModelId, grant *models.Grant) ([]string, []*models.Credential, error) {
	instance := resolved.Instance
	if provider.RouterManaged(instance.TypeKey) || (resolved.IsLua() && !s.providerService.CredentialsEnabled(instance.TypeKey)) {
		return nil, nil, nil
	}
	credentials, err := s.credentialService.All(ctx, instance.ID)
	if err != nil && !errors.Is(err, apierrors.ErrNoCredential) {
		// A storage failure is not an empty pool: surface it instead of
		// telling the client the provider has no keys.
		s.debugFailure("Loading credentials fails",
			"provider_id", instance.ID, "model", model.String(),
			"reason", "credential_load_failed", "error", err,
			grant.LogAttribute())
		return nil, nil, fmt.Errorf("load credentials for provider %q: %w", instance.Name, err)
	}
	if err != nil {
		s.debug("Denying request with no available credentials",
			"provider_id", instance.ID, "model", model.String(),
			"reason", "no_available_credentials", "error", err,
			grant.LogAttribute())
		return nil, nil, fmt.Errorf("%w for provider %q", apierrors.ErrNoCredential, instance.Name)
	}
	policy := effectiveGrant(ctx, grant)
	if policy != nil && viaVirtualGrant(ctx) && !policy.Rules.AllowsProvider(instance.ID) {
		// The provider is reachable only as a member of a granted virtual
		// model; the token has no credential rules for it.
		policy = nil
	}
	filtered := s.filterCredentials(instance.ID, credentials, policy)
	if len(filtered) == 0 {
		s.debug("Denying request with no allowed credentials",
			"provider_id", instance.ID, "model", model.String(),
			"reason", "empty_after_filter", "count", 0, "total", len(credentials),
			grant.LogAttribute())
		return nil, nil, fmt.Errorf("%w for provider %q", apierrors.ErrCredentialNotAllowed, instance.Name)
	}
	s.debug("Allowing request with gated credentials",
		"provider_id", instance.ID, "model", model.String(),
		"count", len(filtered), grant.LogAttribute())
	allowed := make([]string, 0, len(filtered))
	for _, credential := range filtered {
		allowed = append(allowed, credential.ID)
	}
	return allowed, filtered, nil
}

// checkEndpoint rejects the request when the cached model card declares an
// endpoint list excluding the target. Models absent from the cache pass:
// gating acts on declared data only, never on guesses.
func (s *Service) checkEndpoint(ctx context.Context, providerID, modelName, endpoint string) error {
	info, found := s.peekModelInfo(ctx, providerID, modelName)
	if found && !info.SupportsEndpoint(endpoint) {
		return fmt.Errorf("%w: model %s/%s does not serve %s",
			apierrors.ErrEndpointNotSupported, providerID, modelName, endpoint)
	}
	return nil
}

// peekModelInfo returns the cached card of one model, without an upstream
// fetch: the local card first, else the card a network peer offers. found
// is false when neither has a card for it.
func (s *Service) peekModelInfo(ctx context.Context, providerID, modelName string) (models.ModelInfo, bool) {
	return s.modelInfoService.PeekCard(ctx, providerID, modelName)
}

// checkChatRequest rejects a chat request the cached model card says the
// model cannot take: image, audio or file parts outside its input
// modalities, more messages than its cap, or a stream when it cannot
// stream. Models absent from the cache, and limits a card does not declare,
// pass: gating acts on declared data only, never on guesses.
func (s *Service) checkChatRequest(ctx context.Context, providerID, modelName string, request *models.ChatCompletionRequest, stream bool) error {
	info, found := s.peekModelInfo(ctx, providerID, modelName)
	if !found {
		return nil
	}
	if stream && !info.SupportsStreaming() {
		return fmt.Errorf("%w: model %s/%s does not stream",
			apierrors.ErrEndpointNotSupported, providerID, modelName)
	}
	if info.MaxMessages > 0 && int64(len(request.Messages)) > info.MaxMessages {
		return fmt.Errorf("%w: model %s/%s takes at most %d messages, the request has %d",
			apierrors.ErrInputNotSupported, providerID, modelName, info.MaxMessages, len(request.Messages))
	}
	if len(info.InputModalities) == 0 {
		return nil
	}
	for _, modality := range request.InputModalities() {
		if !slices.Contains(info.InputModalities, modality) {
			return fmt.Errorf("%w: model %s/%s does not accept %s input",
				apierrors.ErrInputNotSupported, providerID, modelName, modality)
		}
	}
	return nil
}

// requireModelEnabled enforces the admin model override gate fail-closed:
// missing overrides allow routing, storage failures deny routing.
func (s *Service) requireModelEnabled(ctx context.Context, providerID, modelName string, model models.ModelId, allowDisabled bool) error {
	if allowDisabled {
		return nil
	}
	enabled, err := s.modelInfoService.IsModelEnabled(ctx, providerID, modelName)
	if err != nil {
		return err
	}
	if !enabled {
		return fmt.Errorf("%w: %s", apierrors.ErrModelDisabled, model)
	}
	return nil
}

// requireCapability rejects requests when the backend lacks the handler.
// Lua types check the plugin handler table; Go types check the interface.
func (s *Service) requireCapability(resolved *provider.Resolved, handler string, goSupported bool, goMessage string) error {
	if resolved.IsLua() {
		if !s.providerService.LuaService().HasHandler(resolved.Instance.TypeKey, handler) {
			return fmt.Errorf("%w: provider %q has no %s handler", apierrors.ErrEndpointNotSupported, resolved.Instance.Name, handler)
		}
		return nil
	}
	if !goSupported {
		return fmt.Errorf("%w: %s", apierrors.ErrEndpointNotSupported, goMessage)
	}
	return nil
}

// isCredentialAllowed reports whether id passes the allow-list. Nil means
// unrestricted (admin probes).
func isCredentialAllowed(allowed []string, id string) bool {
	if allowed == nil {
		return true
	}
	for _, a := range allowed {
		if a == id {
			return true
		}
	}
	return false
}

// modelBlamingCodes are the plugin failure codes that blame the model
// itself rather than a key, the client request or the transport.
var modelBlamingCodes = map[string]bool{
	apierrors.CodeModelNotFound: true,
	apierrors.CodeUnavailable:   true,
}

// suspectModel hands a local model that a plugin failure blames to the
// model check. Go backends (virtual, custom) have no check_model, so they
// never check. It runs before dropMissingModel, which evicts the card the
// probe endpoint comes from.
func (s *Service) suspectModel(ctx context.Context, resolution resolvedRequest, err error) {
	if err == nil || s.modelVerifier == nil || !resolution.resolved.IsLua() {
		return
	}
	var providerError *models.ProviderError
	if !errors.As(err, &providerError) || !modelBlamingCodes[providerError.Code] {
		return
	}
	info, _ := s.peekModelInfo(ctx, resolution.providerID, resolution.modelName)
	s.modelVerifier.SuspectModel(resolution.providerID, resolution.modelName, info.ProbeEndpoint())
}

// dropMissingModel removes the model from the info cache when a Go backend
// reports it does not exist upstream. Plugin backends report
// model_not_found, which the plugin runtime handles. Best-effort: the
// original error is always returned untouched.
func (s *Service) dropMissingModel(ctx context.Context, providerID, modelName string, err error) {
	if err == nil {
		return
	}
	modelID := providerID + "/" + modelName
	var providerError *models.ProviderError
	if !errors.As(err, &providerError) {
		s.debug("Retaining cached model after backend error",
			"provider_id", providerID, "model", modelID,
			"reason", "non_provider_error", "error", err)
		return
	}
	if providerError.Code != "not_found" {
		s.debug("Retaining cached model after backend error",
			"provider_id", providerID, "model", modelID,
			"reason", "error_is_not_missing", "code", providerError.Code, "error", err)
		return
	}
	removed, removeError := s.modelInfoService.RemoveModel(ctx, providerID, modelName)
	if removeError != nil {
		s.warn("Removing missing model from cache fails",
			"provider_id", providerID, "model", modelName, "error", removeError)
		return
	}
	if removed {
		s.warn("Dropping missing model from cache",
			"provider_id", providerID, "model", modelName)
	}
}

// Complete routes a non-streaming chat completion request in a single
// backend pass. Lua plugins run their own credential/proxy iteration and
// return the first success or the terminal error as-is.
func (s *Service) Complete(
	ctx context.Context,
	request *models.ChatCompletionRequest,
	grant *models.Grant,
) (*models.ChatCompletionResponse, error) {
	return s.complete(ctx, request, grant, false)
}

// complete is Complete with an explicit admin-override bypass for probes:
// TestModel passes true so manually disabled models stay testable.
func (s *Service) complete(
	ctx context.Context,
	request *models.ChatCompletionRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.ChatCompletionResponse, error) {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointChatCompletions)
	if err != nil {
		return nil, err
	}
	if err := s.checkChatRequest(ctx, resolvedRequest.providerID, resolvedRequest.modelName, request, false); err != nil {
		return nil, err
	}
	if resolvedRequest.resolved.Instance.TypeKey != provider.TypeVirtual {
		request = s.adaptReasoningForModel(ctx, resolvedRequest.providerID, resolvedRequest.modelName, request)
	}
	ctx, session := s.acquireDialogueSession(ctx, request, allowDisabled)
	finishSession := func(response *models.ChatCompletionResponse, callError error) {
		if session == nil {
			return
		}
		if callError == nil && response != nil && len(response.Choices) > 0 {
			session.Commit(ctx, response.Choices[0].Message)
			return
		}
		session.Rollback(ctx)
	}
	resolved := resolvedRequest.resolved
	// Virtual agents resolve from the model name suffix and need no
	// credentials of their own; the outer token snapshot in ctx still
	// restricts the credentials of the member models tried inside. The
	// member response arrives already stamped with the member id.
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.completeOne(ctx, BackendAttempt{Resolved: resolved}, request)
		finishSession(response, err)
		if err != nil {
			s.debugFailure("Chat completion request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointChatCompletions,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.ChatCompletionResponse, error) {
			return s.completeOne(ctx, attempt, request)
		},
		func(ctx context.Context, target network.Target) (*models.ChatCompletionResponse, network.Next, error) {
			return network.RemoteComplete(ctx, target, request)
		})
	finishSession(response, err)
	if err != nil {
		s.debugFailure("Chat completion request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointChatCompletions,
			grant.LogAttribute(), "error", err)
	}
	if response != nil {
		response.Model = request.Model.String()
	}
	return response, err
}

// CompleteStream routes a streaming chat completion request.
// Server-Sent Events are written directly to w.
func (s *Service) CompleteStream(
	ctx context.Context,
	request *models.ChatCompletionRequest,
	w io.Writer,
	grant *models.Grant,
) error {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, false, models.EndpointChatCompletions)
	if err != nil {
		return err
	}
	if err := s.checkChatRequest(ctx, resolvedRequest.providerID, resolvedRequest.modelName, request, true); err != nil {
		return err
	}
	if resolvedRequest.resolved.Instance.TypeKey != provider.TypeVirtual {
		request = s.adaptReasoningForModel(ctx, resolvedRequest.providerID, resolvedRequest.modelName, request)
	}
	ctx, session := s.acquireDialogueSession(ctx, request, false)
	var accumulator *dialogue.StreamAccumulator
	streamWriter := w
	if session != nil {
		accumulator = dialogue.NewStreamAccumulator(w)
		streamWriter = accumulator
	}
	finishStream := func(callError error) {
		if session == nil {
			return
		}
		accumulator.Flush()
		if callError == nil {
			if message, ok := accumulator.Message(); ok {
				session.Commit(ctx, message)
				return
			}
		}
		session.Rollback(ctx)
	}
	resolved := resolvedRequest.resolved
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		err := s.completeStreamOne(ctx, BackendAttempt{Resolved: resolved}, request, streamWriter)
		finishStream(err)
		if err != nil {
			s.debugFailure("Chat stream request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointChatCompletions,
				grant.LogAttribute(), "error", err)
		}
		return err
	}
	// Every leg writes through one gate: once a byte reached the client the
	// stream belongs to that leg and the pool stops failing over.
	gate := httpkit.NewFirstByteGate(streamWriter)
	_, err = pooled(s, ctx, resolvedRequest, request.Model, grant, gate.Written,
		func(ctx context.Context, attempt BackendAttempt) (struct{}, error) {
			stamped := newModelStampWriter(gate, request.Model.String())
			err := s.completeStreamOne(ctx, attempt, request, stamped)
			stamped.Flush()
			return struct{}{}, err
		},
		func(ctx context.Context, target network.Target) (struct{}, network.Next, error) {
			next, err := network.RemoteCompleteStream(ctx, target, request, gate)
			return struct{}{}, next, err
		})
	finishStream(err)
	if err != nil {
		s.debugFailure("Chat stream request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointChatCompletions,
			grant.LogAttribute(), "error", err)
	}
	return err
}

// transcribeOne runs a single transcription pass. Lua plugins iterate
// credentials and proxies internally; Go adapters receive the gated pool.
func (s *Service) transcribeOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.TranscriptionRequest) (*models.TranscriptionResponse, error) {
	if resolved.IsLua() {
		return s.providerService.LuaService().Transcribe(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
	}
	transcriber, ok := resolved.Go.(provider.Transcriber)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not support audio transcription", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := transcriber.Transcribe(ctx, credentials, request, resolved.Instance.Config)
	return response, err
}

// Transcribe routes a POST /v1/audio/transcriptions request in a single
// backend pass over the credential pool.
func (s *Service) Transcribe(
	ctx context.Context,
	request *models.TranscriptionRequest,
	grant *models.Grant,
) (*models.TranscriptionResponse, error) {
	return s.transcribe(ctx, request, grant, false)
}

func (s *Service) transcribe(
	ctx context.Context,
	request *models.TranscriptionRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.TranscriptionResponse, error) {
	task := request.Task
	if task == "" {
		task = "transcribe"
	}
	endpoint := models.EndpointAudioTranscription
	if task == "translate" {
		endpoint = models.EndpointAudioTranslation
	} else if task != "transcribe" {
		return nil, fmt.Errorf("%w: unsupported audio task %q", apierrors.ErrEndpointNotSupported, task)
	}
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, endpoint)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	// Virtual models fall through their members; each member call runs the
	// full pipeline, credential gate included.
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.transcribeOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Audio request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", endpoint,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.Transcriber)
	if err := s.requireCapability(resolved, luaplugin.HandlerTranscriptions, goSupported, fmt.Sprintf("provider %q does not support audio task %q", resolved.Instance.Name, task)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", endpoint,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.TranscriptionResponse, error) {
			return s.transcribeOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
		},
		func(ctx context.Context, target network.Target) (*models.TranscriptionResponse, network.Next, error) {
			return network.RemoteTranscribe(ctx, target, request)
		})
	if err != nil {
		s.debugFailure("Audio request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", endpoint,
			grant.LogAttribute(), "error", err)
	}
	return response, err
}

// speechOne runs a single speech pass. Lua plugins iterate internally;
// Go adapters receive the gated pool.
func (s *Service) speechOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.SpeechRequest) (*models.SpeechResponse, error) {
	if resolved.IsLua() {
		return s.providerService.LuaService().Speech(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
	}
	speaker, ok := resolved.Go.(provider.Speaker)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not support text-to-speech", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := speaker.Speech(ctx, credentials, request, resolved.Instance.Config)
	return response, err
}

// Speech routes a POST /v1/audio/speech request in a single backend pass
// over the credential pool.
func (s *Service) Speech(
	ctx context.Context,
	request *models.SpeechRequest,
	grant *models.Grant,
) (*models.SpeechResponse, error) {
	return s.speech(ctx, request, grant, false)
}

func (s *Service) speech(
	ctx context.Context,
	request *models.SpeechRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.SpeechResponse, error) {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointAudioSpeech)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.speechOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Audio speech request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointAudioSpeech,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.Speaker)
	if err := s.requireCapability(resolved, luaplugin.HandlerSpeech, goSupported, fmt.Sprintf("provider %q does not support text-to-speech", resolved.Instance.Name)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointAudioSpeech,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.SpeechResponse, error) {
			return s.speechOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
		},
		func(ctx context.Context, target network.Target) (*models.SpeechResponse, network.Next, error) {
			return network.RemoteSpeech(ctx, target, request)
		})
	if err != nil {
		s.debugFailure("Audio speech request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointAudioSpeech,
			grant.LogAttribute(), "error", err)
	}
	return response, err
}

// generateImageOne runs a single image generation pass. Lua plugins iterate
// internally; Go adapters receive the gated pool.
func (s *Service) generateImageOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.ImageGenerationRequest) (*models.ImageGenerationResponse, error) {
	if resolved.IsLua() {
		return s.providerService.LuaService().GenerateImage(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
	}
	imageGenerator, ok := resolved.Go.(provider.ImageGenerator)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not support image generation", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := imageGenerator.GenerateImage(ctx, credentials, request, resolved.Instance.Config)
	return response, err
}

// GenerateImage routes a POST /v1/images/generations request in a single
// backend pass over the credential pool.
func (s *Service) GenerateImage(
	ctx context.Context,
	request *models.ImageGenerationRequest,
	grant *models.Grant,
) (*models.ImageGenerationResponse, error) {
	return s.generateImage(ctx, request, grant, false)
}

func (s *Service) generateImage(
	ctx context.Context,
	request *models.ImageGenerationRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.ImageGenerationResponse, error) {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointImagesGenerations)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.generateImageOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Image generation request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointImagesGenerations,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.ImageGenerator)
	if err := s.requireCapability(resolved, luaplugin.HandlerImages, goSupported, fmt.Sprintf("provider %q does not support image generation", resolved.Instance.Name)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointImagesGenerations,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.ImageGenerationResponse, error) {
			return s.generateImageOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
		},
		func(ctx context.Context, target network.Target) (*models.ImageGenerationResponse, network.Next, error) {
			return network.RemoteGenerateImage(ctx, target, request)
		})
	if err != nil {
		s.debugFailure("Image generation request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointImagesGenerations,
			grant.LogAttribute(), "error", err)
	}
	return response, err
}

// embedOne runs a single embeddings pass. Lua plugins iterate internally;
// Go adapters receive the gated pool.
func (s *Service) embedOne(ctx context.Context, resolved *provider.Resolved, credentials []*models.Credential, allowed []string, request *models.EmbeddingsRequest) (*models.EmbeddingsResponse, error) {
	if resolved.IsLua() {
		return s.providerService.LuaService().Embed(ctx, s.handlerMetadata(ctx, resolved, request.Model, allowed), request)
	}
	embedder, ok := resolved.Go.(provider.Embedder)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not support embeddings", apierrors.ErrEndpointNotSupported, resolved.Instance.Name)
	}
	s.logBuiltInBackend(resolved, request.Model, len(credentials), allowed == nil)
	response, err := embedder.Embed(ctx, credentials, request, resolved.Instance.Config)
	return response, err
}

// Embed routes a POST /v1/embeddings request in a single backend pass over
// the credential pool.
func (s *Service) Embed(
	ctx context.Context,
	request *models.EmbeddingsRequest,
	grant *models.Grant,
) (*models.EmbeddingsResponse, error) {
	return s.embed(ctx, request, grant, false)
}

func (s *Service) embed(
	ctx context.Context,
	request *models.EmbeddingsRequest,
	grant *models.Grant,
	allowDisabled bool,
) (*models.EmbeddingsResponse, error) {
	ctx, resolvedRequest, err := s.resolveRequest(ctx, request.Model, grant, allowDisabled, models.EndpointEmbeddings)
	if err != nil {
		return nil, err
	}
	resolved := resolvedRequest.resolved
	// The member response arrives stamped with the member id, as on chat.
	if resolved.Instance.TypeKey == provider.TypeVirtual {
		response, err := s.embedOne(ctx, resolved, nil, nil, request)
		if err != nil {
			s.debugFailure("Embeddings request fails",
				"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
				"model", request.Model.String(), "endpoint", models.EndpointEmbeddings,
				grant.LogAttribute(), "error", err)
		}
		return response, err
	}
	// Capability pre-check: fail loudly before touching the credential gate.
	_, goSupported := resolved.Go.(provider.Embedder)
	if err := s.requireCapability(resolved, luaplugin.HandlerEmbeddings, goSupported, fmt.Sprintf("provider %q does not support embeddings", resolved.Instance.Name)); err != nil {
		s.debug("Denying request without backend capability",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointEmbeddings,
			"reason", "missing_handler", grant.LogAttribute(), "error", err)
		return nil, err
	}
	response, err := pooled(s, ctx, resolvedRequest, request.Model, grant, nil,
		func(ctx context.Context, attempt BackendAttempt) (*models.EmbeddingsResponse, error) {
			return s.embedOne(ctx, attempt.Resolved, attempt.Creds, attempt.Allowed, request)
		},
		func(ctx context.Context, target network.Target) (*models.EmbeddingsResponse, network.Next, error) {
			return network.RemoteEmbed(ctx, target, request)
		})
	if err != nil {
		s.debugFailure("Embeddings request fails",
			"provider_id", resolvedRequest.providerID, "type", resolved.Instance.TypeKey,
			"model", request.Model.String(), "endpoint", models.EndpointEmbeddings,
			grant.LogAttribute(), "error", err)
	}
	if response != nil {
		response.Model = request.Model.String()
	}
	return response, err
}

// GetProviderIDForModel returns the composite provider ID for a given model.
func (s *Service) GetProviderIDForModel(ctx context.Context, modelID models.ModelId) (string, error) {
	providerID, _, err := modelID.Parse()
	if err != nil {
		return "", err
	}
	_, err = s.providerService.Get(ctx, providerID)
	if err != nil {
		return "", err
	}
	return providerID, nil
}
