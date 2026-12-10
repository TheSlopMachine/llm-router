package errors

import (
	"errors"
	"net/http"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestToAPIErrorTable(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"provider not found", ErrProviderNotFound, http.StatusBadRequest, "provider_not_found"},
		{"model disabled", ErrModelDisabled, http.StatusNotFound, "model_not_found"},
		{"endpoint unsupported", ErrEndpointNotSupported, http.StatusBadRequest, "endpoint_not_supported"},
		{"no credential", ErrNoCredential, http.StatusServiceUnavailable, "no_credential"},
		{"provider disabled", ErrProviderDisabled, http.StatusBadRequest, "provider_disabled"},
		{"model not allowed", ErrModelNotAllowed, http.StatusForbidden, "model_not_allowed"},
		{"unauthorized", ErrUnauthorized, http.StatusUnauthorized, "auth_error"},
		{"timeout sentinel", ErrTimeout, http.StatusBadGateway, "timeout"},
		{"rate limited sentinel", ErrRateLimited, http.StatusBadGateway, "rate_limit"},
		{"unknown falls back", errors.New("weird transport failure"), http.StatusBadGateway, "upstream_error"},
		{"timeout text is not sniffed", errors.New("request timeout exceeded"), http.StatusBadGateway, "upstream_error"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ToAPIError(testCase.err)
			if got.Status != testCase.status || got.Code != testCase.code {
				t.Errorf("got %+v, want status=%d code=%q", got, testCase.status, testCase.code)
			}
		})
	}
}

func TestToAPIErrorProviderErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    *models.ProviderError
		status int
		code   string
	}{
		{"verbatim passthrough", &models.ProviderError{StatusCode: 429, Message: "slow", Code: "rate_limit"}, 429, "rate_limit"},
		{"invalid request", &models.ProviderError{StatusCode: 400, Message: "bad", Code: "invalid_request_error"}, 400, "invalid_request_error"},
		{"default code", &models.ProviderError{StatusCode: 502, Message: "boom"}, 502, "server_error"},
		{"out of range status", &models.ProviderError{StatusCode: 200, Message: "weird", Code: "server_error"}, 502, "server_error"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ToAPIError(testCase.err)
			if got.Status != testCase.status || got.Code != testCase.code {
				t.Errorf("got %+v, want status=%d code=%q", got, testCase.status, testCase.code)
			}
		})
	}
}

func TestGoogleErrorMapping(t *testing.T) {
	cases := []struct {
		code       string
		statusIn   int
		wantHTTP   int
		wantStatus string
	}{
		{CodeInvalidRequest, http.StatusBadRequest, http.StatusBadRequest, "INVALID_ARGUMENT"},
		{CodeAuthError, http.StatusUnauthorized, http.StatusUnauthorized, "UNAUTHENTICATED"},
		{CodeModelNotAllowed, http.StatusForbidden, http.StatusForbidden, "PERMISSION_DENIED"},
		{CodeProviderNotFound, http.StatusBadRequest, http.StatusNotFound, "NOT_FOUND"},
		{CodeRateLimit, http.StatusBadGateway, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED"},
		{CodeOverloaded, http.StatusBadGateway, http.StatusServiceUnavailable, "UNAVAILABLE"},
		{CodeNoCredential, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "UNAVAILABLE"},
		{CodeTimeout, http.StatusBadGateway, http.StatusGatewayTimeout, "DEADLINE_EXCEEDED"},
		{CodeProviderDisabled, http.StatusBadRequest, http.StatusBadRequest, "FAILED_PRECONDITION"},
		{CodeServerError, http.StatusInternalServerError, http.StatusInternalServerError, "INTERNAL"},
		{"unknown_code", http.StatusBadGateway, http.StatusBadGateway, "INTERNAL"},
	}
	for _, testCase := range cases {
		t.Run(testCase.code, func(t *testing.T) {
			if got := GoogleStatus(testCase.code, testCase.statusIn); got != testCase.wantHTTP {
				t.Errorf("GoogleStatus(%q, %d) = %d, want %d", testCase.code, testCase.statusIn, got, testCase.wantHTTP)
			}
			if got := GoogleErrorStatus(testCase.code); got != testCase.wantStatus {
				t.Errorf("GoogleErrorStatus(%q) = %q, want %q", testCase.code, got, testCase.wantStatus)
			}
		})
	}
}
