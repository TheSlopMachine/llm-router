// Package virtual implements the virtual-model provider backend: a virtual
// model routes each request to its models in list order (fall-through) and
// fails only when every model failed.
package virtual

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

type stickyKey struct {
	virtualModelID string
	endpoint       string
}

type stickyTarget struct {
	member  models.ModelId
	version int
}

// Adapter implements the provider.GoAdapter interface for virtual models.
type Adapter struct {
	memberRouter   provider.MemberRouter
	virtualService *virtual.GormService
	logger         *slog.Logger

	stickyMutex sync.RWMutex
	sticky      map[stickyKey]stickyTarget
}

// New constructs an Adapter with all dependencies. The router dependency
// enters as the narrow provider.MemberRouter port, so construction order is
// explicit and no setter injection is needed.
func New(memberRouter provider.MemberRouter, virtualService *virtual.GormService, logger *slog.Logger) *Adapter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		memberRouter:   memberRouter,
		virtualService: virtualService,
		logger:         logger,
		sticky:         map[stickyKey]stickyTarget{},
	}
}

func (a *Adapter) orderedMembers(agent *models.VirtualModel, endpoint string, members []virtual.Member, requiredTokens int64) ([]virtual.Member, models.ModelId) {
	key := stickyKey{virtualModelID: agent.ID, endpoint: endpoint}
	a.stickyMutex.RLock()
	target, found := a.sticky[key]
	a.stickyMutex.RUnlock()
	if !found {
		return members, ""
	}
	if target.version != agent.Version {
		a.forgetStickyModel(agent.ID)
		return members, ""
	}
	stickyIndex := -1
	for i, member := range members {
		if member.ID == target.member {
			stickyIndex = i
			break
		}
	}
	if stickyIndex < 0 {
		return members, ""
	}
	if members[stickyIndex].ContextWindow > 0 && requiredTokens > members[stickyIndex].ContextWindow {
		return members, ""
	}
	if stickyIndex == 0 {
		return members, target.member
	}
	// Try the last winning member first; on failure fall through from index 0
	// so higher-priority members recover once available again.
	ordered := make([]virtual.Member, 0, len(members))
	ordered = append(ordered, members[stickyIndex])
	ordered = append(ordered, members[:stickyIndex]...)
	ordered = append(ordered, members[stickyIndex+1:]...)
	return ordered, target.member
}

func (a *Adapter) rememberSticky(agent *models.VirtualModel, endpoint string, member models.ModelId) {
	key := stickyKey{virtualModelID: agent.ID, endpoint: endpoint}
	a.stickyMutex.Lock()
	if a.sticky == nil {
		a.sticky = map[stickyKey]stickyTarget{}
	}
	a.sticky[key] = stickyTarget{member: member, version: agent.Version}
	a.stickyMutex.Unlock()
}

func (a *Adapter) clearStickyIf(agent *models.VirtualModel, endpoint string, member models.ModelId) {
	key := stickyKey{virtualModelID: agent.ID, endpoint: endpoint}
	a.stickyMutex.Lock()
	if current, exists := a.sticky[key]; exists && current.member == member && current.version == agent.Version {
		delete(a.sticky, key)
	}
	a.stickyMutex.Unlock()
}

// forgetStickyModel drops every sticky key of a virtual model. Call it
// when the model is deleted or its version changes.
func (a *Adapter) forgetStickyModel(virtualModelID string) {
	a.stickyMutex.Lock()
	defer a.stickyMutex.Unlock()
	for key := range a.sticky {
		if key.virtualModelID == virtualModelID {
			delete(a.sticky, key)
		}
	}
}

// ForgetModel drops sticky selection of a deleted virtual model.
func (a *Adapter) ForgetModel(virtualModelID string) {
	a.forgetStickyModel(virtualModelID)
}

func (a *Adapter) currentLogger() *slog.Logger {
	if a == nil || a.logger == nil {
		return slog.Default()
	}
	return a.logger
}

// members looks up the virtual model targeted by the request model id
// (virtual/<agent-id>) and returns it with the member queue snapshotted for
// this request. A virtual model without members is an error.
func (a *Adapter) members(ctx context.Context, model models.ModelId, endpoint string) (*models.VirtualModel, []virtual.Member, error) {
	logger := a.currentLogger()
	if a.memberRouter == nil {
		fault := fmt.Errorf("router service not initialized")
		logger.Error("Routing virtual request failed", "model", model.String(), "endpoint", endpoint, "error", fault)
		return nil, nil, fault
	}
	_, agentID, err := model.Parse()
	if err != nil {
		fault := &models.ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: fmt.Sprintf("invalid model id: %s", err)}
		logger.Error("Resolving virtual model failed", "model", model.String(), "endpoint", endpoint, "error", err)
		return nil, nil, fault
	}
	if agentID == "" {
		fault := &models.ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: "virtual model id is required"}
		logger.Error("Resolving virtual model failed", "model", model.String(), "endpoint", endpoint, "reason", "virtual model id is required")
		return nil, nil, fault
	}
	if a.virtualService == nil {
		fault := fmt.Errorf("virtual model service not initialized")
		logger.Error("Resolving virtual model failed", "provider_id", agentID, "model", model.String(), "endpoint", endpoint, "error", fault)
		return nil, nil, fault
	}
	agent, err := a.virtualService.Get(ctx, agentID)
	if err != nil {
		a.forgetStickyModel(agentID)
		fault := &models.ProviderError{StatusCode: 400, Code: "invalid_request_error", Message: fmt.Sprintf("virtual model %q not found", agentID)}
		logger.Error("Resolving virtual model failed", "provider_id", agentID, "model", model.String(), "endpoint", endpoint, "error", err)
		return nil, nil, fault
	}
	if agent.Disabled {
		fault := fmt.Errorf("%w: virtual/%s", apierrors.ErrModelDisabled, agentID)
		logger.Error("Resolving virtual model failed", "provider_id", agent.ID, "model", model.String(), "endpoint", endpoint, "error", fault)
		return nil, nil, fault
	}
	members, err := a.virtualService.LiveMembers(ctx, agent)
	if err != nil {
		logger.Error("Listing virtual members failed", "provider_id", agent.ID, "model", model.String(), "endpoint", endpoint, "error", err)
		return nil, nil, fmt.Errorf("virtual model %q members: %w", agent.Name, err)
	}
	if len(members) == 0 {
		fault := fmt.Errorf("virtual model %q has no models to try", agent.Name)
		logger.Error("Virtual model has no members", "provider_id", agent.ID, "endpoint", endpoint, "count", 0)
		return nil, nil, fault
	}
	return agent, members, nil
}

// fallThrough routes one request of a virtual model to its members in list
// order, each tried at most once. measure, when set, estimates the request
// tokens: a member whose known context window is smaller is skipped. The
// first success wins; otherwise the last error is returned as-is. When every
// member was skipped, the request fails with ErrContextLengthExceeded.
// committed, when set, reports that the client already received output: the
// failing member then ends the request instead of the next member taking over.
func fallThrough[Response any](
	ctx context.Context,
	adapter *Adapter,
	model models.ModelId,
	endpoint string,
	measure func(agent *models.VirtualModel) int64,
	committed func() bool,
	try func(agent *models.VirtualModel, member models.ModelId) (Response, error),
) (Response, error) {
	var empty Response
	agent, members, err := adapter.members(ctx, model, endpoint)
	if err != nil {
		return empty, err
	}
	var requiredTokens int64
	if measure != nil {
		requiredTokens = measure(agent)
	}
	logger := adapter.currentLogger()
	ordered, stickyMember := adapter.orderedMembers(agent, endpoint, members, requiredTokens)
	var lastErr error
	for i, member := range ordered {
		if err := ctx.Err(); err != nil {
			logger.Warn("Virtual request canceled", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i, "error", err)
			return empty, err
		}
		if member.ContextWindow > 0 && requiredTokens > member.ContextWindow {
			logger.Debug("Skipping member model", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i,
				"reason", "context_too_small", "tokens", requiredTokens, "context_window", member.ContextWindow)
			continue
		}
		logger.Debug("Trying member model", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i, "count", len(ordered))
		response, err := try(agent, member.ID)
		if err == nil {
			adapter.rememberSticky(agent, endpoint, member.ID)
			logger.Debug("Member model succeeded", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i)
			return response, nil
		}
		if stickyMember != "" && member.ID == stickyMember {
			adapter.clearStickyIf(agent, endpoint, member.ID)
		}
		lastErr = err
		if committed != nil && committed() {
			logger.Warn("Stopping failover after first byte", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i, "error", err)
			return empty, err
		}
		if i < len(ordered)-1 {
			logger.Warn("Member model failed, trying next", "provider_id", agent.ID, "model", member.ID.String(), "endpoint", endpoint, "attempt", i, "count", len(ordered), "error", err)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: about %d tokens, no model of virtual model %q fits", apierrors.ErrContextLengthExceeded, requiredTokens, agent.Name)
	}
	logger.Warn("All member models failed", "provider_id", agent.ID, "endpoint", endpoint, "count", len(ordered), "error", lastErr)
	return empty, lastErr
}

// measureChat estimates the input tokens of a chat request as one member
// receives it, the virtual model's instruction included.
func measureChat(request *models.ChatCompletionRequest) func(agent *models.VirtualModel) int64 {
	return func(agent *models.VirtualModel) int64 {
		texts := request.InputTexts()
		if agent.Instruction != "" {
			texts = append(texts, agent.Instruction)
		}
		return int64(models.EstimateInputTokens(texts))
	}
}

// measureEmbeddings estimates the largest input of an embeddings request:
// each input is embedded on its own, so the largest one must fit.
func measureEmbeddings(request *models.EmbeddingsRequest) func(agent *models.VirtualModel) int64 {
	return func(*models.VirtualModel) int64 {
		largest := 0
		for _, input := range request.Input {
			largest = max(largest, models.EstimateInputTokens([]string{input}))
		}
		return int64(largest)
	}
}

// memberChatRequest addresses a chat request to one member, with the
// virtual model's instruction prepended as the first user message.
func memberChatRequest(request *models.ChatCompletionRequest, agent *models.VirtualModel, member models.ModelId) *models.ChatCompletionRequest {
	memberRequest := *request
	memberRequest.Model = member
	if agent.Instruction != "" {
		memberRequest.Messages = append([]models.ChatMessage{{Role: "user", Content: agent.Instruction}}, request.Messages...)
	}
	return &memberRequest
}

// ─────────────────────────────────────────────
// GoAdapter Implementation
// ─────────────────────────────────────────────

func (a *Adapter) TypeKey() string {
	return provider.TypeVirtual
}

func (a *Adapter) ValidateCredentials(data map[string]any) error {
	logger := a.currentLogger()
	agentID, _ := data["agent_id"].(string)
	if agentID == "" {
		fault := fmt.Errorf("agent_id is required")
		logger.Error("Validating credentials failed", "reason", "agent id is required")
		return fault
	}

	virtualService := a.virtualService
	if virtualService == nil {
		fault := fmt.Errorf("virtual model service not initialized")
		logger.Error("Validating credentials failed", "provider_id", agentID, "error", fault)
		return fault
	}

	_, err := virtualService.Get(context.Background(), agentID)
	if err != nil {
		fault := fmt.Errorf("virtual model not found: %w", err)
		logger.Error("Validating credentials failed", "provider_id", agentID, "error", err)
		return fault
	}

	logger.Debug("Validating credentials", "provider_id", agentID)
	return nil
}

func (a *Adapter) Complete(
	ctx context.Context,
	_ []*models.Credential,
	request *models.ChatCompletionRequest,
	_ map[string]any,
) (*models.ChatCompletionResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointChatCompletions, measureChat(request), nil,
		func(agent *models.VirtualModel, member models.ModelId) (*models.ChatCompletionResponse, error) {
			return a.memberRouter.Complete(ctx, memberChatRequest(request, agent, member), nil)
		})
}

func (a *Adapter) CompleteStream(
	ctx context.Context,
	_ []*models.Credential,
	request *models.ChatCompletionRequest,
	writer io.Writer,
	_ map[string]any,
) error {
	gate := httpkit.NewFirstByteGate(writer)
	_, err := fallThrough(ctx, a, request.Model, models.EndpointChatCompletions, measureChat(request), gate.Written,
		func(agent *models.VirtualModel, member models.ModelId) (struct{}, error) {
			return struct{}{}, a.memberRouter.CompleteStream(ctx, memberChatRequest(request, agent, member), gate, nil)
		})
	return err
}

func (a *Adapter) Transcribe(
	ctx context.Context,
	_ []*models.Credential,
	request *models.TranscriptionRequest,
	_ map[string]any,
) (*models.TranscriptionResponse, error) {
	endpoint := models.EndpointAudioTranscription
	if request.Task == "translate" {
		endpoint = models.EndpointAudioTranslation
	}
	return fallThrough(ctx, a, request.Model, endpoint, nil, nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.TranscriptionResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.Transcribe(ctx, &memberRequest, nil)
		})
}

func (a *Adapter) Speech(
	ctx context.Context,
	_ []*models.Credential,
	request *models.SpeechRequest,
	_ map[string]any,
) (*models.SpeechResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointAudioSpeech, nil, nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.SpeechResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.Speech(ctx, &memberRequest, nil)
		})
}

func (a *Adapter) GenerateImage(
	ctx context.Context,
	_ []*models.Credential,
	request *models.ImageGenerationRequest,
	_ map[string]any,
) (*models.ImageGenerationResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointImagesGenerations, nil, nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.ImageGenerationResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.GenerateImage(ctx, &memberRequest, nil)
		})
}

func (a *Adapter) Embed(
	ctx context.Context,
	_ []*models.Credential,
	request *models.EmbeddingsRequest,
	_ map[string]any,
) (*models.EmbeddingsResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointEmbeddings, measureEmbeddings(request), nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.EmbeddingsResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.Embed(ctx, &memberRequest, nil)
		})
}

func (a *Adapter) Moderate(
	ctx context.Context,
	_ []*models.Credential,
	request *models.ModerationRequest,
	_ map[string]any,
) (*models.ModerationResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointModerations, nil, nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.ModerationResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.Moderate(ctx, &memberRequest, nil)
		})
}

// SubmitVideo fans one video generation submit out over the member queue.
// The first success wins and its router-side job row (keyed by the winning
// member model) is returned as-is: later polls authorize against that member
// model and route to it directly.
func (a *Adapter) SubmitVideo(
	ctx context.Context,
	_ []*models.Credential,
	request *models.VideoGenerationRequest,
	_ map[string]any,
) (*models.VideoGenerationResponse, error) {
	return fallThrough(ctx, a, request.Model, models.EndpointVideos, nil, nil,
		func(_ *models.VirtualModel, member models.ModelId) (*models.VideoGenerationResponse, error) {
			memberRequest := *request
			memberRequest.Model = member
			return a.memberRouter.SubmitVideo(ctx, &memberRequest, nil)
		})
}

func (a *Adapter) NeedsRefresh(credential *models.Credential) bool {
	a.currentLogger().Debug("Checking credential refresh need")
	return false
}

func (a *Adapter) RefreshCredential(ctx context.Context, credential *models.Credential) (map[string]any, error) {
	return nil, provider.ErrNotRefreshable
}

func (a *Adapter) GetModelInfos(ctx context.Context, credential *models.Credential, _ map[string]any) ([]models.ModelInfo, error) {
	virtualService := a.virtualService
	if virtualService == nil {
		fault := fmt.Errorf("virtual model service not initialized")
		a.currentLogger().Error("Listing virtual models failed", "endpoint", "/models", "error", fault)
		return nil, fault
	}

	agents, err := virtualService.List(ctx)
	if err != nil {
		a.currentLogger().Error("Listing virtual models failed", "endpoint", "/models", "error", err)
		return nil, fmt.Errorf("list virtual models: %w", err)
	}

	modelInfos := make([]models.ModelInfo, len(agents))
	for i, agent := range agents {
		modelInfos[i] = models.ModelInfo{
			Name:        agent.ID,
			DisplayName: agent.Name,
			Description: agent.Description,
		}
	}

	a.currentLogger().Debug("Listing virtual models", "endpoint", "/models", "count", len(modelInfos))
	return modelInfos, nil
}
