package generic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

const maxVideoContentBytes = 512 << 20

const (
	upstreamTimeout      = 60 * time.Second
	maxJSONResponseBytes = 32 << 20
)

// Client wraps HTTP requests to an OpenAI-compatible endpoint.
type Client struct {
	baseURL string
	// httpClient bounds a unary call with its body by Timeout.
	httpClient *http.Client
	// streamClient has no Timeout: http.Client.Timeout also bounds reading
	// the body and would cut streams that run longer. Streams bound only the
	// wait for response headers, by responseHeaderTimeout.
	streamClient          *http.Client
	responseHeaderTimeout time.Duration
	logger                *slog.Logger
}

func newDirectTransport(setting netguard.IPv6Setting) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Force HTTPS through DialContext as well; an inherited custom TLS
	// dialer could otherwise bypass the network setting.
	transport.DialTLS = nil
	transport.DialTLSContext = nil
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport.DialContext = func(ctx context.Context, _ string, address string) (net.Conn, error) {
		network, _, err := setting.Network(ctx)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, address)
	}
	return transport
}

// newClient builds a client over a transport the caller owns and shares, so
// idle upstream connections are reused across requests.
func newClient(baseURL string, transport http.RoundTripper) *Client {
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		httpClient: &http.Client{
			Timeout:   upstreamTimeout,
			Transport: transport,
		},
		streamClient:          &http.Client{Transport: transport},
		responseHeaderTimeout: upstreamTimeout,
		logger:                slog.Default(),
	}
}

// doStream sends httpRequest and bounds only the wait for its response
// headers. The returned function cancels the request context; call it after
// the body is read.
func (c *Client) doStream(httpRequest *http.Request) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithCancelCause(httpRequest.Context())
	timer := time.AfterFunc(c.responseHeaderTimeout, func() { cancel(apierrors.ErrTimeout) })
	response, err := c.streamClient.Do(httpRequest.WithContext(ctx))
	// A timer that already fired has cancelled or is cancelling the request,
	// so the body is unusable even when headers arrived.
	if !timer.Stop() {
		if err == nil {
			response.Body.Close()
		}
		cancel(nil)
		return nil, nil, fmt.Errorf("await response headers: %w", apierrors.ErrTimeout)
	}
	if err != nil {
		cancel(nil)
		return nil, nil, err
	}
	return response, func() { cancel(nil) }, nil
}

// SetLogger installs structured client logging.
func (c *Client) SetLogger(logger *slog.Logger) {
	if logger == nil {
		return
	}
	c.logger = logger
}

func (c *Client) currentLogger() *slog.Logger {
	if c == nil || c.logger == nil {
		return slog.Default()
	}
	return c.logger
}

// decodeJSONResponse decodes a JSON response body with an upper size limit so
// misbehaving upstreams cannot exhaust process memory.
func decodeJSONResponse(body io.Reader, target any) error {
	data, err := io.ReadAll(io.LimitReader(body, maxJSONResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSONResponseBytes {
		return fmt.Errorf("response body exceeds %d bytes", maxJSONResponseBytes)
	}
	return json.Unmarshal(data, target)
}

func truncateBody(body string) string {
	if len(body) > 1000 {
		return body[:1000] + "...[truncated]"
	}
	return body
}

// ChatCompletion sends a non-streaming chat completion request.
func (c *Client) ChatCompletion(
	ctx context.Context,
	apiKey string,
	modelName string,
	request *models.ChatCompletionRequest,
) (*models.ChatCompletionResponse, error) {
	payload, err := passthroughPayload(request, modelName)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	httpRequest, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	if session := dialogue.SessionFromContext(ctx); session != nil && session.ID() != "" {
		httpRequest.Header.Set("X-Session-ID", session.ID())
	}

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/chat/completions", "model", modelName, "error", err)
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/chat/completions", "model", modelName, "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return nil, classified
	}

	var result models.ChatCompletionResponse
	if err := decodeJSONResponse(response.Body, &result); err != nil {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/chat/completions", "model", modelName, "error", err)
		return nil, fmt.Errorf("decode response: %w", err)
	}

	c.currentLogger().Debug("Upstream request succeeded", "endpoint", "/chat/completions", "model", modelName)
	return &result, nil
}

// ChatCompletionStream sends a streaming chat completion request.
func (c *Client) ChatCompletionStream(
	ctx context.Context,
	apiKey string,
	modelName string,
	request *models.ChatCompletionRequest,
	writer io.Writer,
) error {
	payload, err := passthroughPayload(request, modelName)
	if err != nil {
		return err
	}
	payload["stream"] = true

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	httpRequest, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	httpRequest.Header.Set("Accept", "text/event-stream")
	if session := dialogue.SessionFromContext(ctx); session != nil && session.ID() != "" {
		httpRequest.Header.Set("X-Session-ID", session.ID())
	}

	response, release, err := c.doStream(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/chat/completions", "model", modelName, "error", err)
		return fmt.Errorf("http request: %w", err)
	}
	defer release()
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/chat/completions", "model", modelName, "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return classified
	}

	_, err = io.Copy(writer, response.Body)
	if err != nil {
		c.currentLogger().Warn("Upstream stream read fails", "endpoint", "/chat/completions", "model", modelName, "error", err)
	}
	return err
}

// ListModels fetches the available models from the provider.
// Tolerant of compat variances: 404 is not an error (routing still works),
// extra fields like object/limit are ignored.
func (c *Client) ListModels(ctx context.Context, apiKey string) ([]models.ModelInfo, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/models", "error", err)
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusNotFound {
		c.currentLogger().Debug("Upstream model catalog missing", "endpoint", "/models")
		return nil, nil
	}

	if response.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/models", "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return nil, classified
	}

	var result struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			Created int64  `json:"created"`
		} `json:"data"`
	}

	if err := decodeJSONResponse(response.Body, &result); err != nil {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/models", "error", err)
		return nil, fmt.Errorf("decode response: %w", err)
	}

	modelsList := make([]models.ModelInfo, 0, len(result.Data))
	for _, entry := range result.Data {
		if strings.TrimSpace(entry.ID) == "" {
			continue
		}
		modelsList = append(modelsList, models.ModelInfo{
			Name:        entry.ID,
			DisplayName: entry.ID,
		})
	}

	return modelsList, nil
}

// passthroughPayload forwards the normalized request as-is, replacing only
// the composite ModelId with the upstream model name. The struct owns the
// OpenAI schema; the adapter holds no field allowlist.
func passthroughPayload(request *models.ChatCompletionRequest, modelName string) (map[string]any, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("normalize request: %w", err)
	}
	payload["model"] = modelName
	return payload, nil
}

// videoPayload forwards the normalized video request as-is, replacing only
// the composite ModelId with the upstream model name.
func videoPayload(request *models.VideoGenerationRequest, modelName string) (map[string]any, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("marshal video request: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("normalize video request: %w", err)
	}
	payload["model"] = modelName
	return payload, nil
}

// postVideoJSON sends one JSON video request and decodes the JSON answer.
func (c *Client) postVideoJSON(ctx context.Context, apiKey, path string, payload map[string]any, output *models.VideoGenerationResponse) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", path, "error", err)
		return fmt.Errorf("http request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusAccepted {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", path, "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return classified
	}
	if err := decodeJSONResponse(response.Body, output); err != nil {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", path, "error", err)
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// SubmitVideo posts one video generation request to the upstream.
func (c *Client) SubmitVideo(ctx context.Context, apiKey, modelName string, request *models.VideoGenerationRequest) (*models.VideoGenerationResponse, error) {
	payload, err := videoPayload(request, modelName)
	if err != nil {
		return nil, err
	}
	var output models.VideoGenerationResponse
	if err := c.postVideoJSON(ctx, apiKey, "/videos", payload, &output); err != nil {
		return nil, err
	}
	if output.ID == "" {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos", "model", modelName, "reason", "empty job id")
		return nil, fmt.Errorf("decode response: empty job id")
	}
	if !models.ValidVideoStatus(output.Status) {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos", "model", modelName, "reason", "unknown job status")
		return nil, fmt.Errorf("decode response: unknown job status %q", output.Status)
	}
	return &output, nil
}

// validateVideoJobID rejects empty or dot-segment job identifiers that
// url.PathEscape does not neutralize.
func validateVideoJobID(upstreamJobID string) error {
	if upstreamJobID == "" || upstreamJobID == "." || upstreamJobID == ".." {
		return fmt.Errorf("invalid upstream job id %q", upstreamJobID)
	}
	return nil
}

// PollVideo fetches one upstream video job status.
func (c *Client) PollVideo(ctx context.Context, apiKey, upstreamJobID string) (*models.VideoGenerationResponse, error) {
	if err := validateVideoJobID(upstreamJobID); err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/videos/"+url.PathEscape(upstreamJobID), nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/videos", "error", err)
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/videos", "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return nil, classified
	}
	var output models.VideoGenerationResponse
	if err := decodeJSONResponse(response.Body, &output); err != nil {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos", "error", err)
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if !models.ValidVideoStatus(output.Status) {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos", "reason", "unknown job status")
		return nil, fmt.Errorf("decode response: unknown job status %q", output.Status)
	}
	return &output, nil
}

// VideoContent downloads one upstream video asset.
func (c *Client) VideoContent(ctx context.Context, apiKey, upstreamJobID string, index int) (*models.VideoContentResponse, error) {
	if err := validateVideoJobID(upstreamJobID); err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/videos/%s/content?index=%d", c.baseURL, url.PathEscape(upstreamJobID), index), nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/videos/content", "error", err)
		return nil, fmt.Errorf("http request: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/videos/content", "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return nil, classified
	}
	if response.ContentLength > maxVideoContentBytes {
		response.Body.Close()
		return nil, fmt.Errorf("decode response: video is larger than %d bytes", maxVideoContentBytes)
	}
	var first [1]byte
	n, err := response.Body.Read(first[:])
	if err != nil && !errors.Is(err, io.EOF) {
		response.Body.Close()
		c.currentLogger().Warn("Upstream video read fails", "endpoint", "/videos/content", "error", err)
		return nil, fmt.Errorf("read video: %w", err)
	}
	if n == 0 {
		response.Body.Close()
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos/content", "reason", "empty video")
		return nil, fmt.Errorf("decode response: empty video")
	}
	body := &cappedVideoBody{
		reader: io.MultiReader(bytes.NewReader(first[:n]), response.Body),
		closer: response.Body,
		left:   maxVideoContentBytes - int64(n),
	}
	return &models.VideoContentResponse{Body: body, ContentType: response.Header.Get("Content-Type")}, nil
}

// cappedVideoBody streams a video and rejects a body past maxVideoContentBytes.
type cappedVideoBody struct {
	reader io.Reader
	closer io.Closer
	left   int64
}

func (body *cappedVideoBody) Read(p []byte) (int, error) {
	if body.left < 0 {
		return 0, fmt.Errorf("video is larger than %d bytes", maxVideoContentBytes)
	}
	if int64(len(p)) > body.left+1 {
		p = p[:body.left+1]
	}
	n, err := body.reader.Read(p)
	body.left -= int64(n)
	if body.left < 0 {
		return n, fmt.Errorf("video is larger than %d bytes", maxVideoContentBytes)
	}
	return n, err
}

func (body *cappedVideoBody) Close() error {
	return body.closer.Close()
}

// ListVideoModels fetches the upstream video model catalog. A 404 is not
// an error: upstreams without a video catalog still route video jobs.
func (c *Client) ListVideoModels(ctx context.Context, apiKey string) ([]models.VideoModel, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/videos/models", nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		c.currentLogger().Warn("Upstream request fails", "endpoint", "/videos/models", "error", err)
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		c.currentLogger().Debug("Upstream video catalog missing", "endpoint", "/videos/models")
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		classified := classifyHTTPError(response.StatusCode, string(bodyBytes))
		c.currentLogger().Warn("Upstream response reports error", "endpoint", "/videos/models", "status", response.StatusCode, "body", truncateBody(string(bodyBytes)))
		return nil, classified
	}
	var result models.VideoModelsListResponse
	if err := decodeJSONResponse(response.Body, &result); err != nil {
		c.currentLogger().Warn("Upstream response decoding fails", "endpoint", "/videos/models", "error", err)
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if result.Data == nil {
		return []models.VideoModel{}, nil
	}
	return result.Data, nil
}
