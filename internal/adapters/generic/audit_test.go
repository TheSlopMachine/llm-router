package generic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPollVideoAndContentEscapeJobID(t *testing.T) {
	var seenPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.EscapedPath())
		if strings.Contains(r.URL.RawPath, "content") || strings.Contains(r.URL.Path, "content") {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"job","status":"completed"}`))
	}))
	t.Cleanup(server.Close)

	client := newClient(server.URL, server.Client().Transport)
	if _, err := client.PollVideo(context.Background(), "key", "../../admin/secret"); err != nil {
		t.Fatalf("PollVideo failed: %v", err)
	}
	if _, err := client.VideoContent(context.Background(), "key", "../../admin/secret", 0); err != nil {
		t.Fatalf("VideoContent failed: %v", err)
	}
	if len(seenPaths) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(seenPaths))
	}
	for _, path := range seenPaths {
		if !strings.Contains(path, "%2F") {
			t.Fatalf("job id path traversal was not escaped: %q", path)
		}
	}
	for _, invalidID := range []string{"", ".", ".."} {
		if _, err := client.PollVideo(context.Background(), "key", invalidID); err == nil {
			t.Fatalf("PollVideo must reject invalid job id %q", invalidID)
		}
		if _, err := client.VideoContent(context.Background(), "key", invalidID, 0); err == nil {
			t.Fatalf("VideoContent must reject invalid job id %q", invalidID)
		}
	}
}

func TestChatCompletionLimitsJSONResponseSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"big","choices":[{"message":{"content":"`)
		chunk := strings.Repeat("a", 64<<10)
		// Write slightly more than maxJSONResponseBytes.
		for written := 0; written <= maxJSONResponseBytes; written += len(chunk) {
			_, _ = io.WriteString(w, chunk)
		}
		_, _ = io.WriteString(w, `"}}]}`)
	}))
	t.Cleanup(server.Close)

	client := newClient(server.URL, server.Client().Transport)
	_, err := client.ChatCompletion(context.Background(), "key", "gpt-upstream", chatRequestFor(customModel))
	if err == nil {
		t.Fatal("expected oversized JSON response to fail, got nil error")
	}
}
