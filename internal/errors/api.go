package errors

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// Wire error codes. Single source of truth for status/code strings
// rendered on both API surfaces.
const (
	CodeInvalidRequest      = "invalid_request_error"
	CodeNotFound            = "not_found"
	CodeProviderNotFound    = "provider_not_found"
	CodeModelNotFound       = "model_not_found"
	CodeEndpointUnsupported = "endpoint_not_supported"
	CodeContextLength       = "context_length_exceeded"
	CodeNoCredential        = "no_credential"
	CodeProviderDisabled    = "provider_disabled"
	CodeModelNotAllowed     = "model_not_allowed"
	CodeProviderNotAllowed  = "provider_not_allowed"
	CodeCredentialNotAllow  = "credential_not_allowed"
	CodeAuthError           = "auth_error"
	CodeMissingToken        = "missing_token"
	CodeInvalidToken        = "invalid_token"
	CodePaymentRequired     = "payment_required"
	CodeRateLimit           = "rate_limit"
	CodeQuotaExceeded       = "quota_exceeded"
	CodeOverloaded          = "overloaded"
	CodeTimeout             = "timeout"
	CodeTransportError      = "transport_error"
	CodeUpstreamError       = "upstream_error"
	CodeModelUnavailable    = "model_unavailable"
	CodeStructuralFault     = "structural_fault"
	CodeServerError         = "server_error"
	CodeInternalError       = "internal_error"
	CodeNetworkReentry      = "network_reentry"
	CodeNetworkBusy         = "network_busy"
	CodeAuthenticationError = "authentication_error"
	CodePermissionDenied    = "permission_denied"
	CodeInsufficientQuota   = "insufficient_quota"
	CodeUnavailable         = "unavailable"
)

// APIError is the transport mapping of a domain error: HTTP status plus the
// wire code. Both API surfaces (OpenAI /v1 and dashboard) render from it.
type APIError struct {
	Status int
	Code   string
}

// LogLevel is the severity of a failed request. A limit or an empty
// credential pool is an expected state the caller can act on: warn. A
// server-side status is a fault: error. Every other client-side status warns.
func (e APIError) LogLevel() slog.Level {
	switch e.Code {
	case CodeRateLimit, CodeQuotaExceeded, CodeInsufficientQuota, CodePaymentRequired, CodeOverloaded, CodeNoCredential, CodeNetworkBusy:
		return slog.LevelWarn
	}
	if e.Status >= http.StatusInternalServerError {
		return slog.LevelError
	}
	return slog.LevelWarn
}

// wireCodeMetadata consolidates the wire mapping tables below: Anthropic error
// type, OpenAI error type, Google gRPC status, and per-protocol HTTP status
// overrides (0 keeps the router status).
type wireCodeMetadata struct {
	anthropicType string
	openAIType    string
	anthropicHTTP int
	googleStatus  string
	googleHTTP    int
}

var wireMetadata = map[string]wireCodeMetadata{
	CodeInvalidRequest:      {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "INVALID_ARGUMENT", googleHTTP: http.StatusBadRequest},
	CodeNotFound:            {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "NOT_FOUND", googleHTTP: http.StatusNotFound},
	CodeModelNotFound:       {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "NOT_FOUND", googleHTTP: http.StatusNotFound},
	CodeEndpointUnsupported: {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "INVALID_ARGUMENT", googleHTTP: http.StatusBadRequest},
	CodeContextLength:       {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "INVALID_ARGUMENT", googleHTTP: http.StatusBadRequest},
	CodeModelNotAllowed:     {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "PERMISSION_DENIED", googleHTTP: http.StatusForbidden},
	CodeProviderNotAllowed:  {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "PERMISSION_DENIED", googleHTTP: http.StatusForbidden},
	CodeCredentialNotAllow:  {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "PERMISSION_DENIED", googleHTTP: http.StatusForbidden},
	CodeProviderNotFound:    {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "NOT_FOUND", googleHTTP: http.StatusNotFound},
	CodeProviderDisabled:    {anthropicType: CodeInvalidRequest, openAIType: CodeInvalidRequest, googleStatus: "FAILED_PRECONDITION", googleHTTP: http.StatusBadRequest},
	CodeAuthError:           {anthropicType: "authentication_error", openAIType: CodeInvalidRequest, googleStatus: "UNAUTHENTICATED", googleHTTP: http.StatusUnauthorized},
	CodeMissingToken:        {anthropicType: "authentication_error", openAIType: CodeInvalidRequest, googleStatus: "UNAUTHENTICATED", googleHTTP: http.StatusUnauthorized},
	CodeInvalidToken:        {anthropicType: "authentication_error", openAIType: CodeInvalidRequest, googleStatus: "UNAUTHENTICATED", googleHTTP: http.StatusUnauthorized},
	CodePaymentRequired:     {anthropicType: "permission_error", openAIType: CodeInvalidRequest, googleStatus: "PERMISSION_DENIED", googleHTTP: http.StatusForbidden},
	CodeRateLimit:           {anthropicType: "rate_limit_error", openAIType: "rate_limit_error", anthropicHTTP: 429, googleStatus: "RESOURCE_EXHAUSTED", googleHTTP: http.StatusTooManyRequests},
	CodeQuotaExceeded:       {anthropicType: "rate_limit_error", openAIType: "rate_limit_error", anthropicHTTP: 429, googleStatus: "RESOURCE_EXHAUSTED", googleHTTP: http.StatusTooManyRequests},
	CodeOverloaded:          {anthropicType: "overloaded_error", openAIType: CodeServerError, anthropicHTTP: 529, googleStatus: "UNAVAILABLE", googleHTTP: http.StatusServiceUnavailable},
	CodeNoCredential:        {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "UNAVAILABLE", googleHTTP: http.StatusServiceUnavailable},
	CodeTimeout:             {anthropicType: "api_error", openAIType: "api_error", googleStatus: "DEADLINE_EXCEEDED", googleHTTP: http.StatusGatewayTimeout},
	CodeTransportError:      {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "UNAVAILABLE", googleHTTP: http.StatusServiceUnavailable},
	CodeUpstreamError:       {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "INTERNAL"},
	CodeModelUnavailable:    {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "UNAVAILABLE", googleHTTP: http.StatusServiceUnavailable},
	CodeStructuralFault:     {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "INTERNAL"},
	CodeServerError:         {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "INTERNAL"},
	CodeInternalError:       {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "INTERNAL"},
	CodeNetworkReentry:      {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "INTERNAL"},
	CodeNetworkBusy:         {anthropicType: "rate_limit_error", openAIType: "rate_limit_error", anthropicHTTP: 429, googleStatus: "RESOURCE_EXHAUSTED", googleHTTP: http.StatusTooManyRequests},
	CodeAuthenticationError: {anthropicType: "authentication_error", openAIType: CodeInvalidRequest, googleStatus: "UNAUTHENTICATED", googleHTTP: http.StatusUnauthorized},
	CodePermissionDenied:    {anthropicType: "permission_error", openAIType: CodeInvalidRequest, googleStatus: "PERMISSION_DENIED", googleHTTP: http.StatusForbidden},
	CodeInsufficientQuota:   {anthropicType: "rate_limit_error", openAIType: "rate_limit_error", anthropicHTTP: 429, googleStatus: "RESOURCE_EXHAUSTED", googleHTTP: http.StatusTooManyRequests},
	CodeUnavailable:         {anthropicType: "api_error", openAIType: CodeServerError, googleStatus: "UNAVAILABLE", googleHTTP: http.StatusServiceUnavailable},
}

// ToAPIError maps any domain error to its wire representation. Single source
// of truth for status/code selection; no message-substring matching.
// ProviderError carries its own status and code: the plugin already
// produced the terminal OpenAI-shaped error, so the router renders it
// verbatim after sanitizing the status into range.
func ToAPIError(err error) APIError {
	var providerError *models.ProviderError
	if errors.As(err, &providerError) {
		status := providerError.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		code := providerError.Code
		if code == "" {
			code = CodeServerError
		}
		return APIError{Status: status, Code: code}
	}
	switch {
	case errors.Is(err, ErrProviderNotFound):
		return APIError{http.StatusBadRequest, CodeProviderNotFound}
	case errors.Is(err, ErrModelDisabled):
		return APIError{http.StatusNotFound, CodeModelNotFound}
	case errors.Is(err, ErrEndpointNotSupported):
		return APIError{http.StatusBadRequest, CodeEndpointUnsupported}
	case errors.Is(err, ErrInputNotSupported):
		return APIError{http.StatusBadRequest, CodeInvalidRequest}
	case errors.Is(err, ErrContextLengthExceeded):
		return APIError{http.StatusBadRequest, CodeContextLength}
	case errors.Is(err, ErrNoCredential):
		return APIError{http.StatusServiceUnavailable, CodeNoCredential}
	case errors.Is(err, ErrProviderDisabled):
		return APIError{http.StatusBadRequest, CodeProviderDisabled}
	case errors.Is(err, ErrModelNotAllowed):
		return APIError{http.StatusForbidden, CodeModelNotAllowed}
	case errors.Is(err, ErrProviderNotAllowed):
		return APIError{http.StatusForbidden, CodeProviderNotAllowed}
	case errors.Is(err, ErrCredentialNotAllowed):
		return APIError{http.StatusForbidden, CodeCredentialNotAllow}
	case errors.Is(err, ErrUnauthorized):
		return APIError{http.StatusUnauthorized, CodeAuthError}
	case errors.Is(err, ErrTimeout):
		return APIError{http.StatusBadGateway, CodeTimeout}
	case errors.Is(err, ErrRateLimited):
		return APIError{http.StatusBadGateway, CodeRateLimit}
	case errors.Is(err, ErrNetworkReentry):
		return APIError{http.StatusLoopDetected, CodeNetworkReentry}
	default:
		return APIError{http.StatusBadGateway, CodeUpstreamError}
	}
}

// AnthropicErrorType maps a wire code to its Anthropic error type. Single
// source of truth for the negotiated {type:error,error:{type,message}}
// envelope served on Anthropic-style requests.
func AnthropicErrorType(code string) string {
	if m, ok := wireMetadata[code]; ok {
		return m.anthropicType
	}
	return "api_error"
}

// AnthropicStatus maps a wire status to the Anthropic HTTP status: rate
// limits surface as 429 and congestion as 529; everything else keeps the
// shared status.
func AnthropicStatus(code string, status int) int {
	if m, ok := wireMetadata[code]; ok && m.anthropicHTTP != 0 {
		return m.anthropicHTTP
	}
	return status
}

// ErrorTypeForCode maps a wire code to its OpenAI error type.
func ErrorTypeForCode(code string) string {
	if m, ok := wireMetadata[code]; ok {
		return m.openAIType
	}
	return CodeInvalidRequest
}

// GoogleErrorStatus maps a wire code to its Google RPC status string.
func GoogleErrorStatus(code string) string {
	if metadata, ok := wireMetadata[code]; ok && metadata.googleStatus != "" {
		return metadata.googleStatus
	}
	return "INTERNAL"
}

// GoogleStatus maps a wire code and status to the Google HTTP status.
func GoogleStatus(code string, status int) int {
	if metadata, ok := wireMetadata[code]; ok && metadata.googleHTTP != 0 {
		return metadata.googleHTTP
	}
	return status
}
