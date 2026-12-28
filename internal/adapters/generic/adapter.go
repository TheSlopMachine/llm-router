// Package generic provides a generic OpenAI-compatible backend for custom providers.
package generic

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
)

// Adapter implements the generic OpenAI-compatible backend for custom providers.
type Adapter struct {
	logger       *slog.Logger
	proxyService *proxypool.Service
	directIPv6   netguard.IPv6Setting

	stickyMutex       sync.RWMutex
	stickyCredentials map[string]string

	directTransportOnce sync.Once
	directTransport     *http.Transport
}

// sharedDirectTransport returns the one direct transport of the adapter.
// Every client and every proxy route's direct leg share it: a transport per
// request would leave its idle connection open until the idle timeout, and
// no later request would reuse it.
func (a *Adapter) sharedDirectTransport() *http.Transport {
	a.directTransportOnce.Do(func() {
		a.directTransport = newDirectTransport(a.directIPv6)
	})
	return a.directTransport
}

func (a *Adapter) orderCredentials(ctx context.Context, providerID string, credentials []*models.Credential) ([]*models.Credential, string) {
	if len(credentials) <= 1 {
		return credentials, ""
	}
	var priority []string
	if session := dialogue.SessionFromContext(ctx); session != nil {
		if id := session.Credential(providerID); id != "" {
			priority = append(priority, id)
		}
	}
	a.stickyMutex.RLock()
	stickyID := a.stickyCredentials[providerID]
	a.stickyMutex.RUnlock()
	if stickyID != "" && (len(priority) == 0 || priority[0] != stickyID) {
		priority = append(priority, stickyID)
	}
	if len(priority) == 0 {
		return credentials, ""
	}
	ordered := make([]*models.Credential, 0, len(credentials))
	promoted := make(map[string]bool, len(priority))
	for _, id := range priority {
		for _, credential := range credentials {
			if credential != nil && credential.ID == id {
				ordered = append(ordered, credential)
				promoted[id] = true
				break
			}
		}
	}
	if len(ordered) == 0 {
		return credentials, ""
	}
	for _, credential := range credentials {
		if credential != nil && promoted[credential.ID] {
			continue
		}
		ordered = append(ordered, credential)
	}
	return ordered, ordered[0].ID
}

func (a *Adapter) rememberCredential(ctx context.Context, providerID, credentialID string) {
	if providerID == "" || credentialID == "" {
		return
	}
	a.stickyMutex.Lock()
	if a.stickyCredentials == nil {
		a.stickyCredentials = map[string]string{}
	}
	a.stickyCredentials[providerID] = credentialID
	a.stickyMutex.Unlock()
	if session := dialogue.SessionFromContext(ctx); session != nil {
		session.SetCredential(providerID, credentialID)
	}
}

// ForgetProvider drops the sticky credential of a deleted provider.
func (a *Adapter) ForgetProvider(providerID string) {
	if a == nil || providerID == "" {
		return
	}
	a.stickyMutex.Lock()
	delete(a.stickyCredentials, providerID)
	a.stickyMutex.Unlock()
}

func (a *Adapter) clearStickyCredentialIf(providerID, credentialID string) {
	if providerID == "" || credentialID == "" {
		return
	}
	a.stickyMutex.Lock()
	if a.stickyCredentials[providerID] == credentialID {
		delete(a.stickyCredentials, providerID)
	}
	a.stickyMutex.Unlock()
}

// SetLogger wires the logger for backend lines.
func (a *Adapter) SetLogger(l *slog.Logger) { a.logger = l }

// SetProxyService wires the proxy router for custom providers.
func (a *Adapter) SetProxyService(service *proxypool.Service) { a.proxyService = service }

// SetDirectIPv6 wires the network setting of direct connections. Call it
// before the adapter serves requests.
func (a *Adapter) SetDirectIPv6(setting netguard.IPv6Setting) { a.directIPv6 = setting }

func (a *Adapter) currentLogger() *slog.Logger {
	if a == nil || a.logger == nil {
		return slog.Default()
	}
	return a.logger
}

func (a *Adapter) TypeKey() string { return provider.TypeCustom }

func (a *Adapter) ValidateCredentials(data map[string]any) error {
	apiKey, _ := data["api_key"].(string)
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		err := fmt.Errorf("custom provider: api_key is required")
		a.currentLogger().Debug("Credential validation fails", "endpoint", "/models", "error", err)
		return err
	}
	if len(apiKey) < 8 {
		err := fmt.Errorf("custom provider: api_key appears invalid (too short)")
		a.currentLogger().Debug("Credential validation fails", "endpoint", "/models", "error", err)
		return err
	}
	a.currentLogger().Debug("Validating credentials", "endpoint", "/models")
	return nil
}

func baseURLFromConfig(config map[string]any) (string, error) {
	raw, _ := config["base_url"].(string)
	return models.NormalizeBaseURL(raw)
}

// withCredentialFailover tries attempt once per credential and returns the
// first success. The last error wins when every attempt fails. An empty pool
// fails closed with "no credentials available".
func withCredentialFailover[Response any](
	credentials []*models.Credential,
	attempt func(apiKey string) (Response, error),
) (Response, error) {
	var empty Response
	var lastErr error
	for _, credential := range credentials {
		var apiKey string
		if credential != nil {
			apiKey = credential.DataString("api_key")
		}
		response, err := attempt(apiKey)
		if err == nil {
			return response, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no credentials available")
	}
	return empty, lastErr
}

func withCredentialFailoverLogged[Response any](
	logger *slog.Logger,
	model string,
	endpoint string,
	credentials []*models.Credential,
	attempt func(apiKey string) (Response, error),
) (Response, error) {
	if logger == nil {
		logger = slog.Default()
	}
	var empty Response
	var lastErr error
	for attemptIndex, credential := range credentials {
		var apiKey string
		if credential != nil {
			apiKey = credential.DataString("api_key")
		}
		logger.Debug("Trying credential", "model", model, "endpoint", endpoint, "attempt", attemptIndex, "count", len(credentials))
		response, err := attempt(apiKey)
		if err == nil {
			return response, nil
		}
		lastErr = err
		if attemptIndex < len(credentials)-1 {
			logger.Warn("Credential attempt fails, trying next", "model", model, "endpoint", endpoint, "attempt", attemptIndex, "error", err)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no credentials available")
	}
	logger.Debug("All credentials fail", "model", model, "endpoint", endpoint, "count", len(credentials), "error", lastErr)
	return empty, lastErr
}

func (a *Adapter) clientFor(baseURL string, providerConfig map[string]any) *Client {
	return a.clientForSession(context.Background(), "", baseURL, providerConfig)
}

func (a *Adapter) clientForSession(ctx context.Context, providerID string, baseURL string, providerConfig map[string]any) *Client {
	var transport http.RoundTripper = a.sharedDirectTransport()
	if a.proxyService != nil {
		if cfg, err := models.ParseProviderProxyConfig(providerConfig); err == nil && cfg.Pool != "" {
			var stickyKey string
			var stickyTTL time.Duration
			if session := dialogue.SessionFromContext(ctx); session != nil && session.ID() != "" {
				stickyKey = "custom:" + providerID + ":" + session.ID()
				stickyTTL = dialogue.SessionTTL
			}
			transport = a.proxyService.NewHTTPTransport(proxypool.HTTPTransportOptions{
				ProviderID:      providerID,
				TypeKey:         provider.TypeCustom,
				DirectTransport: a.sharedDirectTransport(),
				Overrides: proxypool.ProxyRouteOverrides{
					ExplicitConfig: &cfg,
					StickyKey:      stickyKey,
					StickyTTL:      stickyTTL,
				},
			})
		}
	}
	client := newClient(baseURL, transport)
	client.SetLogger(a.currentLogger())
	return client
}

func withStickyCredentialFailover[Response any](
	ctx context.Context,
	adapter *Adapter,
	providerID string,
	model string,
	endpoint string,
	credentials []*models.Credential,
	committed func() bool,
	attempt func(apiKey string) (Response, error),
) (Response, error) {
	logger := adapter.currentLogger()
	ordered, stickyID := adapter.orderCredentials(ctx, providerID, credentials)
	var empty Response
	var lastErr error
	for attemptIndex, credential := range ordered {
		var apiKey string
		var credentialID string
		if credential != nil {
			apiKey = credential.DataString("api_key")
			credentialID = credential.ID
		}
		logger.Debug("Trying credential", "model", model, "endpoint", endpoint, "attempt", attemptIndex, "count", len(ordered))
		response, err := attempt(apiKey)
		if err == nil {
			adapter.rememberCredential(ctx, providerID, credentialID)
			return response, nil
		}
		if stickyID != "" && credentialID == stickyID {
			adapter.clearStickyCredentialIf(providerID, credentialID)
		}
		lastErr = err
		// Output already reached the client: a next key would append a
		// second answer to the first one.
		if committed != nil && committed() {
			logger.Warn("Stopping failover after first byte", "model", model, "endpoint", endpoint, "attempt", attemptIndex, "error", err)
			return empty, err
		}
		if attemptIndex < len(ordered)-1 {
			logger.Warn("Credential attempt fails, trying next", "model", model, "endpoint", endpoint, "attempt", attemptIndex, "error", err)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no credentials available")
	}
	logger.Debug("All credentials fail", "model", model, "endpoint", endpoint, "count", len(ordered), "error", lastErr)
	return empty, lastErr
}

func (a *Adapter) Complete(
	ctx context.Context,
	credentials []*models.Credential,
	request *models.ChatCompletionRequest,
	providerConfig map[string]any,
) (*models.ChatCompletionResponse, error) {
	adapterType, _, modelName, err := request.Model.ParseFull()
	if err != nil {
		a.currentLogger().Debug("Model validation fails", "endpoint", "/chat/completions", "error", err)
		return nil, fmt.Errorf("invalid model id: %w", err)
	}
	if adapterType != provider.TypeCustom {
		err := fmt.Errorf("generic adapter called for non-custom model %q", request.Model)
		a.currentLogger().Debug("Model validation fails", "endpoint", "/chat/completions", "model", request.Model.String(), "error", err)
		return nil, err
	}
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/chat/completions", "model", request.Model.String(), "error", err)
		return nil, err
	}
	if len(credentials) == 0 {
		err := fmt.Errorf("no credentials available")
		a.currentLogger().Debug("All credentials fail", "endpoint", "/chat/completions", "model", request.Model.String(), "count", 0, "error", err)
		return nil, err
	}
	providerID, _, _ := request.Model.Parse()
	client := a.clientForSession(ctx, providerID, baseURL, providerConfig)
	return withStickyCredentialFailover(ctx, a, providerID, request.Model.String(), "/chat/completions", credentials, nil, func(apiKey string) (*models.ChatCompletionResponse, error) {
		return client.ChatCompletion(ctx, apiKey, modelName, request)
	})
}

func (a *Adapter) CompleteStream(
	ctx context.Context,
	credentials []*models.Credential,
	request *models.ChatCompletionRequest,
	writer io.Writer,
	providerConfig map[string]any,
) error {
	adapterType, _, modelName, err := request.Model.ParseFull()
	if err != nil {
		a.currentLogger().Debug("Model validation fails", "endpoint", "/chat/completions", "error", err)
		return fmt.Errorf("invalid model id: %w", err)
	}
	if adapterType != provider.TypeCustom {
		fault := fmt.Errorf("generic adapter called for non-custom model %q", request.Model)
		a.currentLogger().Debug("Model validation fails", "endpoint", "/chat/completions", "model", request.Model.String(), "error", fault)
		return fault
	}
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/chat/completions", "model", request.Model.String(), "error", err)
		return err
	}
	if len(credentials) == 0 {
		fault := fmt.Errorf("no credentials available")
		a.currentLogger().Debug("All credentials fail", "endpoint", "/chat/completions", "model", request.Model.String(), "count", 0, "error", fault)
		return fault
	}
	providerID, _, _ := request.Model.Parse()
	client := a.clientForSession(ctx, providerID, baseURL, providerConfig)
	gate := httpkit.NewFirstByteGate(writer)
	_, err = withStickyCredentialFailover(ctx, a, providerID, request.Model.String(), "/chat/completions", credentials, gate.Written, func(apiKey string) (struct{}, error) {
		return struct{}{}, client.ChatCompletionStream(ctx, apiKey, modelName, request, gate)
	})
	return err
}

func (a *Adapter) NeedsRefresh(credential *models.Credential) bool { return false }

func (a *Adapter) RefreshCredential(ctx context.Context, credential *models.Credential) (map[string]any, error) {
	return nil, provider.ErrNotRefreshable
}

func (a *Adapter) GetModelInfos(
	ctx context.Context,
	credential *models.Credential,
	providerConfig map[string]any,
) ([]models.ModelInfo, error) {
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/models", "error", err)
		return nil, err
	}
	apiKey := ""
	if credential != nil {
		apiKey = credential.DataString("api_key")
	}
	client := a.clientFor(baseURL, providerConfig)
	infos, err := client.ListModels(ctx, apiKey)
	if err != nil {
		a.currentLogger().Debug("Model listing fails", "endpoint", "/models", "error", err)
		return nil, err
	}
	a.currentLogger().Debug("Listing models", "endpoint", "/models", "count", len(infos))
	return infos, nil
}

// SubmitVideo routes one video generation submit over the credential pool.
func (a *Adapter) SubmitVideo(
	ctx context.Context,
	credentials []*models.Credential,
	request *models.VideoGenerationRequest,
	providerConfig map[string]any,
) (*models.VideoGenerationResponse, error) {
	adapterType, _, modelName, err := request.Model.ParseFull()
	if err != nil {
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos", "error", err)
		return nil, fmt.Errorf("invalid model id: %w", err)
	}
	if adapterType != provider.TypeCustom {
		fault := fmt.Errorf("generic adapter called for non-custom model %q", request.Model)
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos", "model", request.Model.String(), "error", fault)
		return nil, fault
	}
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/videos", "model", request.Model.String(), "error", err)
		return nil, err
	}
	if len(credentials) == 0 {
		fault := fmt.Errorf("no credentials available")
		a.currentLogger().Debug("All credentials fail", "endpoint", "/videos", "model", request.Model.String(), "count", 0, "error", fault)
		return nil, fault
	}
	client := a.clientFor(baseURL, providerConfig)
	return withCredentialFailoverLogged(a.currentLogger(), request.Model.String(), "/videos", credentials, func(apiKey string) (*models.VideoGenerationResponse, error) {
		return client.SubmitVideo(ctx, apiKey, modelName, request)
	})
}

// PollVideo routes one video status poll over the credential pool.
func (a *Adapter) PollVideo(
	ctx context.Context,
	credentials []*models.Credential,
	model models.ModelId,
	upstreamJobID string,
	providerConfig map[string]any,
) (*models.VideoGenerationResponse, error) {
	adapterType, _, _, err := model.ParseFull()
	if err != nil {
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos", "error", err)
		return nil, fmt.Errorf("invalid model id: %w", err)
	}
	if adapterType != provider.TypeCustom {
		fault := fmt.Errorf("generic adapter called for non-custom model %q", model)
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos", "model", model.String(), "error", fault)
		return nil, fault
	}
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/videos", "model", model.String(), "error", err)
		return nil, err
	}
	if len(credentials) == 0 {
		fault := fmt.Errorf("no credentials available")
		a.currentLogger().Debug("All credentials fail", "endpoint", "/videos", "model", model.String(), "count", 0, "error", fault)
		return nil, fault
	}
	client := a.clientFor(baseURL, providerConfig)
	return withCredentialFailoverLogged(a.currentLogger(), model.String(), "/videos", credentials, func(apiKey string) (*models.VideoGenerationResponse, error) {
		return client.PollVideo(ctx, apiKey, upstreamJobID)
	})
}

// VideoContent routes one video asset download over the credential pool.
func (a *Adapter) VideoContent(
	ctx context.Context,
	credentials []*models.Credential,
	model models.ModelId,
	upstreamJobID string,
	index int,
	providerConfig map[string]any,
) (*models.VideoContentResponse, error) {
	adapterType, _, _, err := model.ParseFull()
	if err != nil {
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos/content", "error", err)
		return nil, fmt.Errorf("invalid model id: %w", err)
	}
	if adapterType != provider.TypeCustom {
		fault := fmt.Errorf("generic adapter called for non-custom model %q", model)
		a.currentLogger().Debug("Model validation fails", "endpoint", "/videos/content", "model", model.String(), "error", fault)
		return nil, fault
	}
	baseURL, err := baseURLFromConfig(providerConfig)
	if err != nil {
		a.currentLogger().Debug("Provider configuration read fails", "endpoint", "/videos/content", "model", model.String(), "error", err)
		return nil, err
	}
	if len(credentials) == 0 {
		fault := fmt.Errorf("no credentials available")
		a.currentLogger().Debug("All credentials fail", "endpoint", "/videos/content", "model", model.String(), "count", 0, "error", fault)
		return nil, fault
	}
	client := a.clientFor(baseURL, providerConfig)
	return withCredentialFailoverLogged(a.currentLogger(), model.String(), "/videos/content", credentials, func(apiKey string) (*models.VideoContentResponse, error) {
		return client.VideoContent(ctx, apiKey, upstreamJobID, index)
	})
}

// classifyHTTPError maps upstream status codes to terminal OpenAI-shaped
// errors. The body rides the message (bounded); message text never decides
// the code.
func classifyHTTPError(status int, body string) error {
	message := strings.TrimSpace(body)
	if message == "" {
		message = fmt.Sprintf("unexpected status %d", status)
	}
	if len(message) > 1024 {
		message = message[:1024] + "…[truncated]"
	}
	code := "server_error"
	switch status {
	case 400:
		code = "invalid_request_error"
	case 401:
		code = "authentication_error"
	case 402:
		code = "payment_required"
	case 404:
		code = "not_found"
	case 429:
		code = "rate_limit"
	}
	return &models.ProviderError{StatusCode: status, Message: message, Code: code}
}
