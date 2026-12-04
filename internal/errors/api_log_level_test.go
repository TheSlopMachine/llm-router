package errors

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestAPIErrorLogLevel(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want slog.Level
	}{
		{"rate limit sentinel warns", ErrRateLimited, slog.LevelWarn},
		{"no credential warns", ErrNoCredential, slog.LevelWarn},
		{"provider not found warns", ErrProviderNotFound, slog.LevelWarn},
		{"model not allowed warns", ErrModelNotAllowed, slog.LevelWarn},
		{"timeout is an error", ErrTimeout, slog.LevelError},
		{"unknown upstream failure is an error", errors.New("connection reset"), slog.LevelError},
		{"plugin quota with 429 warns", &models.ProviderError{StatusCode: 429, Code: "insufficient_quota"}, slog.LevelWarn},
		{"plugin quota code with 502 warns", &models.ProviderError{StatusCode: 502, Code: CodeQuotaExceeded}, slog.LevelWarn},
		{"plugin 503 is an error", &models.ProviderError{StatusCode: 503, Code: "server_error"}, slog.LevelError},
		{"plugin 400 warns", &models.ProviderError{StatusCode: 400, Code: "invalid_request_error"}, slog.LevelWarn},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ToAPIError(testCase.err).LogLevel(); got != testCase.want {
				t.Errorf("got %v, want %v", got, testCase.want)
			}
		})
	}
}
