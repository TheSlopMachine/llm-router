package errors

import (
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// wireExpectation spells out every protocol mapping of one wire code. The
// table is the contract: a changed mapping must change this table too.
type wireExpectation struct {
	code             string
	anthropicType    string
	openAIType       string
	anthropicStatus  int
	googleStatusName string
	googleHTTPStatus int
}

// routerStatus is the status the router assigned before protocol mapping.
const routerStatus = 418

func TestWireMappingsPerCode(t *testing.T) {
	t.Parallel()
	cases := []wireExpectation{
		{CodeInvalidRequest, "invalid_request_error", "invalid_request_error", routerStatus, "INVALID_ARGUMENT", 400},
		{CodeNotFound, "invalid_request_error", "invalid_request_error", routerStatus, "NOT_FOUND", 404},
		{CodeModelNotFound, "invalid_request_error", "invalid_request_error", routerStatus, "NOT_FOUND", 404},
		{CodeEndpointUnsupported, "invalid_request_error", "invalid_request_error", routerStatus, "INVALID_ARGUMENT", 400},
		{CodeContextLength, "invalid_request_error", "invalid_request_error", routerStatus, "INVALID_ARGUMENT", 400},
		{CodeModelNotAllowed, "invalid_request_error", "invalid_request_error", routerStatus, "PERMISSION_DENIED", 403},
		{CodeProviderNotAllowed, "invalid_request_error", "invalid_request_error", routerStatus, "PERMISSION_DENIED", 403},
		{CodeCredentialNotAllow, "invalid_request_error", "invalid_request_error", routerStatus, "PERMISSION_DENIED", 403},
		{CodeProviderNotFound, "invalid_request_error", "invalid_request_error", routerStatus, "NOT_FOUND", 404},
		{CodeProviderDisabled, "invalid_request_error", "invalid_request_error", routerStatus, "FAILED_PRECONDITION", 400},
		{CodeAuthError, "authentication_error", "invalid_request_error", routerStatus, "UNAUTHENTICATED", 401},
		{CodeMissingToken, "authentication_error", "invalid_request_error", routerStatus, "UNAUTHENTICATED", 401},
		{CodeInvalidToken, "authentication_error", "invalid_request_error", routerStatus, "UNAUTHENTICATED", 401},
		{CodePaymentRequired, "permission_error", "invalid_request_error", routerStatus, "PERMISSION_DENIED", 403},
		{CodeRateLimit, "rate_limit_error", "rate_limit_error", 429, "RESOURCE_EXHAUSTED", 429},
		{CodeQuotaExceeded, "rate_limit_error", "rate_limit_error", 429, "RESOURCE_EXHAUSTED", 429},
		{CodeOverloaded, "overloaded_error", "server_error", 529, "UNAVAILABLE", 503},
		{CodeNoCredential, "api_error", "server_error", routerStatus, "UNAVAILABLE", 503},
		{CodeTimeout, "api_error", "api_error", routerStatus, "DEADLINE_EXCEEDED", 504},
		{CodeTransportError, "api_error", "server_error", routerStatus, "UNAVAILABLE", 503},
		{CodeUpstreamError, "api_error", "server_error", routerStatus, "INTERNAL", routerStatus},
		{CodeModelUnavailable, "api_error", "server_error", routerStatus, "UNAVAILABLE", 503},
		{CodeStructuralFault, "api_error", "server_error", routerStatus, "INTERNAL", routerStatus},
		{CodeServerError, "api_error", "server_error", routerStatus, "INTERNAL", routerStatus},
		{CodeInternalError, "api_error", "server_error", routerStatus, "INTERNAL", routerStatus},
		{CodeNetworkReentry, "api_error", "server_error", routerStatus, "INTERNAL", routerStatus},
		{CodeNetworkBusy, "rate_limit_error", "rate_limit_error", 429, "RESOURCE_EXHAUSTED", 429},
		{CodeAuthenticationError, "authentication_error", "invalid_request_error", routerStatus, "UNAUTHENTICATED", 401},
		{CodePermissionDenied, "permission_error", "invalid_request_error", routerStatus, "PERMISSION_DENIED", 403},
		{CodeInsufficientQuota, "rate_limit_error", "rate_limit_error", 429, "RESOURCE_EXHAUSTED", 429},
		{CodeUnavailable, "api_error", "server_error", routerStatus, "UNAVAILABLE", 503},
	}
	if len(cases) != len(wireMetadata) {
		t.Fatalf("table covers %d codes, wireMetadata holds %d", len(cases), len(wireMetadata))
	}
	for _, testCase := range cases {
		t.Run(testCase.code, func(t *testing.T) {
			t.Parallel()
			if got := AnthropicErrorType(testCase.code); got != testCase.anthropicType {
				t.Errorf("AnthropicErrorType = %q, want %q", got, testCase.anthropicType)
			}
			if got := ErrorTypeForCode(testCase.code); got != testCase.openAIType {
				t.Errorf("ErrorTypeForCode = %q, want %q", got, testCase.openAIType)
			}
			if got := AnthropicStatus(testCase.code, routerStatus); got != testCase.anthropicStatus {
				t.Errorf("AnthropicStatus = %d, want %d", got, testCase.anthropicStatus)
			}
			if got := GoogleErrorStatus(testCase.code); got != testCase.googleStatusName {
				t.Errorf("GoogleErrorStatus = %q, want %q", got, testCase.googleStatusName)
			}
			if got := GoogleStatus(testCase.code, routerStatus); got != testCase.googleHTTPStatus {
				t.Errorf("GoogleStatus = %d, want %d", got, testCase.googleHTTPStatus)
			}
		})
	}
}

func TestWireMappingsUnknownCode(t *testing.T) {
	t.Parallel()
	const unknown = "code_nobody_registered"
	if got := AnthropicErrorType(unknown); got != "api_error" {
		t.Errorf("AnthropicErrorType = %q, want api_error", got)
	}
	if got := ErrorTypeForCode(unknown); got != CodeInvalidRequest {
		t.Errorf("ErrorTypeForCode = %q, want %q", got, CodeInvalidRequest)
	}
	if got := AnthropicStatus(unknown, 502); got != 502 {
		t.Errorf("AnthropicStatus = %d, want the router status 502", got)
	}
	if got := GoogleErrorStatus(unknown); got != "INTERNAL" {
		t.Errorf("GoogleErrorStatus = %q, want INTERNAL", got)
	}
	if got := GoogleStatus(unknown, 502); got != 502 {
		t.Errorf("GoogleStatus = %d, want the router status 502", got)
	}
}

func TestToAPIErrorRemainingSentinels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"input not supported", ErrInputNotSupported, http.StatusBadRequest, CodeInvalidRequest},
		{"context length", ErrContextLengthExceeded, http.StatusBadRequest, CodeContextLength},
		{"provider not allowed", ErrProviderNotAllowed, http.StatusForbidden, CodeProviderNotAllowed},
		{"credential not allowed", ErrCredentialNotAllowed, http.StatusForbidden, CodeCredentialNotAllow},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			for _, err := range []error{testCase.err, fmt.Errorf("while routing: %w", testCase.err)} {
				got := ToAPIError(err)
				if got.Status != testCase.status || got.Code != testCase.code {
					t.Errorf("%v: got %+v, want status=%d code=%q", err, got, testCase.status, testCase.code)
				}
			}
		})
	}
}

func TestToAPIErrorAndLogLevelBoundaries(t *testing.T) {
	t.Parallel()
	// Exact status boundaries: 399 clamps, 400 stays, 599 stays, 600 clamps.
	for _, tc := range []struct {
		status int
		want   int
	}{
		{399, http.StatusBadGateway},
		{400, 400},
		{599, 599},
		{600, http.StatusBadGateway},
	} {
		got := ToAPIError(&models.ProviderError{StatusCode: tc.status, Code: CodeServerError, Message: "msg"})
		if got.Status != tc.want {
			t.Errorf("status %d: got %d, want %d", tc.status, got.Status, tc.want)
		}
	}
	if got := (APIError{Status: 499, Code: CodeInvalidRequest}).LogLevel(); got != slog.LevelWarn {
		t.Errorf("499 log level = %v, want Warn", got)
	}
	if got := (APIError{Status: 500, Code: CodeInvalidRequest}).LogLevel(); got != slog.LevelError {
		t.Errorf("500 log level = %v, want Error", got)
	}
}

func TestStructuredErrorFormatting(t *testing.T) {
	t.Parallel()
	if got := NewNotFoundError("provider", "").Error(); got != "provider not found" {
		t.Errorf("empty id NotFoundError = %q", got)
	}
	if got := NewNotFoundError("provider", "p1").Error(); got != `provider "p1" not found` {
		t.Errorf("with id NotFoundError = %q", got)
	}
	if got := NewValidationError("", "required").Error(); got != "validation failed: required" {
		t.Errorf("empty field ValidationError = %q", got)
	}
	if got := NewValidationError("model", "required").Error(); got != "validation failed for model: required" {
		t.Errorf("with field ValidationError = %q", got)
	}
}
