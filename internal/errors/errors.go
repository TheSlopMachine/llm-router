// Package errors defines standard error types used across llm-router services.
package errors

import (
	"errors"
	"fmt"
)

// Standard sentinel errors
var (
	// ErrNotFound is returned when a requested resource does not exist
	ErrNotFound = errors.New("not found")

	// ErrAlreadyExists is returned when attempting to create a duplicate resource
	ErrAlreadyExists = errors.New("already exists")

	// ErrConcurrentUpdate is returned when an update carries a stale version:
	// someone else changed the record since the caller read it
	ErrConcurrentUpdate = errors.New("modified by another process, refresh and try again")

	// ErrInvalidInput is returned when input validation fails
	ErrInvalidInput = errors.New("invalid input")

	// ErrUnauthorized is returned for authentication failures
	ErrUnauthorized = errors.New("unauthorized")

	// ErrForbidden is returned for authorization failures
	ErrForbidden = errors.New("forbidden")

	// ErrModelNotAllowed is returned when a token's rules forbid the requested model
	ErrModelNotAllowed = errors.New("model not allowed by token rules")

	// ErrProviderNotAllowed is returned when a token's rules forbid the requested provider
	ErrProviderNotAllowed = errors.New("provider not allowed by token rules")

	// ErrCredentialNotAllowed is returned when a token's rules forbid all credentials for a provider
	ErrCredentialNotAllowed = errors.New("no allowed credential available for provider")

	// ErrNoCredential is returned when no credential is available for a provider
	ErrNoCredential = errors.New("no credential available for provider")

	// ErrProviderNotFound is returned when no provider can handle a given ModelId
	ErrProviderNotFound = errors.New("provider not found for model")
	// ErrProviderDisabled is returned when the provider is switched off
	ErrProviderDisabled = errors.New("provider is disabled")

	// ErrModelDisabled is returned when an admin override disables the requested model
	ErrModelDisabled = errors.New("model is disabled by administrator")

	// ErrEndpointNotSupported is returned when the provider or model does
	// not serve the requested endpoint (e.g. audio/transcriptions)
	ErrEndpointNotSupported = errors.New("endpoint not supported")
	// ErrInputNotSupported is returned when the request carries an input
	// modality (a file, for example) the model card does not declare.
	ErrInputNotSupported = errors.New("input not supported")
	// ErrContextLengthExceeded is returned when the request is larger than
	// the context window of every model that could serve it.
	ErrContextLengthExceeded = errors.New("request exceeds the context window")

	// ErrTimeout marks upstream timeouts outside the ProviderError path
	// (e.g. transport-level deadlines). Prefer ProviderError with
	// ErrorTypeUpstream when an upstream response exists.
	ErrTimeout = errors.New("upstream timeout")

	// ErrRateLimited marks upstream rate limits outside the ProviderError
	// path. Prefer ProviderError with ErrorTypeRateLimit when an upstream
	// response exists.
	ErrRateLimited = errors.New("upstream rate limited")
)

// NotFoundError wraps ErrNotFound with context about what was not found
type NotFoundError struct {
	Resource string
	ID       string
}

func (e *NotFoundError) Error() string {
	if e.ID != "" {
		return fmt.Sprintf("%s %q not found", e.Resource, e.ID)
	}
	return fmt.Sprintf("%s not found", e.Resource)
}

func (e *NotFoundError) Unwrap() error {
	return ErrNotFound
}

// NewNotFoundError creates a NotFoundError
func NewNotFoundError(resource, id string) error {
	return &NotFoundError{Resource: resource, ID: id}
}

// ValidationError wraps ErrInvalidInput with details about what failed validation
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("validation failed for %s: %s", e.Field, e.Message)
	}
	return fmt.Sprintf("validation failed: %s", e.Message)
}

func (e *ValidationError) Unwrap() error {
	return ErrInvalidInput
}

// NewValidationError creates a ValidationError
func NewValidationError(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}
