package generic

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestPassthroughPayloadForwardsAllFields(t *testing.T) {
	seed := int64(42)
	user := "u-1"
	tier := "flex"
	effort := "high"
	temperature := 0.0
	request := &models.ChatCompletionRequest{
		Model:           "custom/gpt-5",
		Messages:        []models.ChatMessage{{Role: "user", Content: "hi"}},
		Temperature:     &temperature,
		Seed:            &seed,
		User:            &user,
		ServiceTier:     &tier,
		ReasoningEffort: &effort,
		ResponseFormat:  map[string]any{"type": "json_object"},
		ToolChoice:      "auto",
	}
	payload, err := passthroughPayload(request, "gpt-5-upstream")
	if err != nil {
		t.Fatalf("passthrough: %v", err)
	}
	if payload["model"] != "gpt-5-upstream" {
		t.Errorf("model not replaced: %v", payload["model"])
	}
	for _, key := range []string{"messages", "seed", "user", "service_tier", "reasoning_effort", "response_format", "tool_choice"} {
		if _, ok := payload[key]; !ok {
			t.Errorf("field %q dropped from payload", key)
		}
	}
	if payload["temperature"] != 0.0 {
		t.Errorf("a sent zero temperature must be forwarded, got %v", payload["temperature"])
	}
	if _, ok := payload["top_p"]; ok {
		t.Errorf("an unset top_p must stay omitted, got %v", payload["top_p"])
	}
}

func TestChatCompletionStreamOutlivesUnaryTimeout(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\"}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	client := newClient(server.URL, server.Client().Transport)
	client.httpClient.Timeout = 100 * time.Millisecond
	client.responseHeaderTimeout = 100 * time.Millisecond

	var buffer bytes.Buffer
	if err := client.ChatCompletionStream(context.Background(), "some-key", "gpt-upstream", chatRequestFor(customModel), &buffer); err != nil {
		t.Fatalf("stream longer than the timeouts must finish: %v", err)
	}
	if buffer.String() != "data: {\"id\":\"c1\"}\n\ndata: [DONE]\n\n" {
		t.Fatalf("forwarded body %q", buffer.String())
	}
}

func TestChatCompletionStreamBoundsResponseHeaderWait(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client := newClient(server.URL, server.Client().Transport)
	client.responseHeaderTimeout = 50 * time.Millisecond

	err := client.ChatCompletionStream(context.Background(), "some-key", "gpt-upstream", chatRequestFor(customModel), io.Discard)
	if !errors.Is(err, apierrors.ErrTimeout) {
		t.Fatalf("late response headers: got %v, want ErrTimeout", err)
	}
}
