package v1

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// recordRouteMetric builds and records the shared MetricEvent for one routed
// non-streaming request. Chat usage attaches only when provided.
// Metrics only: no logs emit here; callers log validation, deny and router
// outcomes at the edge with endpoint, code, model, provider_id and error.
func (h *Handler) recordRouteMetric(ctx context.Context, start time.Time, model models.ModelId, grant *models.Grant, duration time.Duration, err error, usage *models.ChatCompletionUsage) {
	providerType, _, _ := model.Parse()
	providerID, _ := h.router.GetProviderIDForModel(ctx, model)
	tokenID := grant.TokenID()
	event := models.MetricEvent{
		Timestamp:    start,
		ProviderID:   providerID,
		ProviderType: providerType,
		Model:        model,
		TokenID:      tokenID,
		Duration:     duration,
		StatusCode:   http.StatusOK,
	}
	if err == nil && usage != nil && usage.TotalTokens > 0 {
		event.TokensInput = int64(usage.PromptTokens)
		event.TokensOutput = int64(usage.CompletionTokens)
	}
	if err != nil {
		routerError := h.classifyError(err)
		event.StatusCode = routerError.status
		event.ErrorType = routerError.code
	}
	h.metrics.RecordRequest(event)
}

// BuildStreamMetricEvent builds the shared MetricEvent for one streaming
// request that committed (status 200 already sent). A mid-stream failure
// records the classified status and code, the same mapping as unary
// requests. usage carries the token counts seen in the stream (nil when the
// upstream sent none).
func BuildStreamMetricEvent(start time.Time, model models.ModelId, providerID, tokenID string, duration time.Duration, streamErr error, usage *models.ChatCompletionUsage) models.MetricEvent {
	providerType, _, _ := model.Parse()
	event := models.MetricEvent{
		Timestamp:    start,
		ProviderID:   providerID,
		ProviderType: providerType,
		Model:        model,
		TokenID:      tokenID,
		Duration:     duration,
		StatusCode:   http.StatusOK,
	}
	if usage != nil {
		event.TokensInput = int64(usage.PromptTokens)
		event.TokensOutput = int64(usage.CompletionTokens)
	}
	if streamErr != nil {
		apiError := apierrors.ToAPIError(streamErr)
		event.StatusCode = apiError.Status
		event.ErrorType = apiError.Code
	}
	return event
}

// MarshalOpenAIStreamError renders the OpenAI-shaped error envelope sent as
// an SSE data frame when a stream fails mid-flight. The message follows the
// edge contract (WireMessage): plugin messages verbatim, never a wrapped Go
// error chain. Callers own the write and flush so the Anthropic path
// (translatedWriter.emit) stays separate.
func MarshalOpenAIStreamError(streamErr error) ([]byte, error) {
	code := apierrors.ToAPIError(streamErr).Code
	return json.Marshal(models.OpenAIError{
		Error: models.OpenAIErrorBody{
			Message: WireMessage(streamErr),
			Type:    apierrors.ErrorTypeForCode(code),
			Code:    code,
		},
	})
}

// StreamMetricsTap forwards OpenAI SSE bytes unchanged and keeps what
// metrics need from the data frames: the last usage object and the model
// that answered (the router stamps it on every frame; a virtual request
// carries its member). Partial frames stay buffered until their newline.
type StreamMetricsTap struct {
	next    io.Writer
	flusher interface{ Flush() }
	pending []byte
	usage   *models.ChatCompletionUsage
	model   models.ModelId
}

// NewStreamMetricsTap wraps next; flusher receives forwarded Flush calls.
func NewStreamMetricsTap(next io.Writer, flusher interface{ Flush() }) *StreamMetricsTap {
	return &StreamMetricsTap{next: next, flusher: flusher}
}

// Write forwards p and inspects every complete line. A line longer than
// httpkit.MaxSSEFrame passes through without inspection.
func (t *StreamMetricsTap) Write(p []byte) (int, error) {
	if len(t.pending)+len(p) > httpkit.MaxSSEFrame {
		// Find the last newline in p so we can resume inspecting the next
		// complete line without buffering an oversized frame in memory.
		lastNewline := bytes.LastIndexByte(p, '\n')
		t.pending = nil
		if lastNewline >= 0 && lastNewline+1 < len(p) {
			tail := p[lastNewline+1:]
			if len(tail) <= httpkit.MaxSSEFrame {
				t.pending = append([]byte(nil), tail...)
			}
		}
		return t.next.Write(p)
	}
	t.pending = append(t.pending, p...)
	consumed := 0
	for {
		newline := bytes.IndexByte(t.pending[consumed:], '\n')
		if newline < 0 {
			break
		}
		t.inspect(t.pending[consumed : consumed+newline])
		consumed += newline + 1
	}
	if consumed > 0 {
		remaining := copy(t.pending, t.pending[consumed:])
		t.pending = t.pending[:remaining]
	}
	return t.next.Write(p)
}

// Flush forwards to the downstream flusher.
func (t *StreamMetricsTap) Flush() {
	if t.flusher != nil {
		t.flusher.Flush()
	}
}

// Usage returns the last usage object seen, or nil.
func (t *StreamMetricsTap) Usage() *models.ChatCompletionUsage { return t.usage }

// Model returns the answering model from the first frame that named one,
// or requested when none did.
func (t *StreamMetricsTap) Model(requested models.ModelId) models.ModelId {
	if t.model != "" {
		return t.model
	}
	return requested
}

func (t *StreamMetricsTap) inspect(line []byte) {
	payload, found := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !found {
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || payload[0] != '{' {
		return
	}
	needsModel := t.model == ""
	needsUsage := bytes.Contains(payload, []byte(`"usage"`))
	if !needsModel && !needsUsage {
		return
	}
	var chunk struct {
		Model string                      `json:"model"`
		Usage *models.ChatCompletionUsage `json:"usage"`
	}
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return
	}
	if needsModel && chunk.Model != "" {
		t.model = models.ModelId(chunk.Model)
	}
	if chunk.Usage != nil {
		t.usage = chunk.Usage
	}
}

// answeredModel is the model a unary chat response names (stamped by the
// router), or requested when the request failed or the response names none.
// Metrics attribute the request to it, so a virtual request counts against
// the member that answered.
func answeredModel(requested models.ModelId, response *models.ChatCompletionResponse) models.ModelId {
	if response != nil && response.Model != "" {
		return models.ModelId(response.Model)
	}
	return requested
}

// WriteOpenAIStreamError marshals the error envelope and emits it as an SSE
// data frame. It shares the exact write sequence of the OpenAI streaming
// paths; the dashboard path keeps its own guarded write on top of
// MarshalOpenAIStreamError.
func WriteOpenAIStreamError(w io.Writer, flusher interface{ Flush() }, streamErr error) {
	payload, _ := MarshalOpenAIStreamError(streamErr)
	fmt.Fprintf(w, "data: %s\n\n", payload)
	flusher.Flush()
}
