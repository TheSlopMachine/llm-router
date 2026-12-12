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

	// ErrNetworkReentry marks a request that would enter a router network
	// while it already runs for one. Only the origin routes into a network.
	ErrNetworkReentry = errors.New("request already runs for a router network")

	// ErrInviteInvalid marks an invite code that does not parse or whose
	// proof fails.
	ErrInviteInvalid = errors.New("invite code is not valid")
	// ErrInviteExpired marks an invite past its expiry or revoked.
	ErrInviteExpired = errors.New("invite expired or was revoked")
	// ErrInviteUsed marks an invite with no uses left.
	ErrInviteUsed = errors.New("invite was already used")
	// ErrInviteUnreachable marks a join where no listed address answered.
	ErrInviteUnreachable = errors.New("no address in the invite answers")
	// ErrInviteIssuerOffline marks a join whose invite issuer cannot be
	// reached to count the use.
	ErrInviteIssuerOffline = errors.New("the node that issued the invite is offline")
	// ErrNetworkProtocolMismatch marks a peer that speaks another link
	// protocol version.
	ErrNetworkProtocolMismatch = errors.New("the peer runs an incompatible router version")
	// ErrNetworkAlreadyJoined marks a join of a network this router is in.
	ErrNetworkAlreadyJoined = errors.New("this router is already a member of the network")
	// ErrNetworkNodeRemoved marks an action of a node the network removed.
	ErrNetworkNodeRemoved = errors.New("this node was removed from the network")
	// ErrNetworkNoReachableMember marks an invite request while no member
	// has a public address.
	ErrNetworkNoReachableMember = errors.New("no member of the network has a public address")
	// ErrProviderUnshareable marks a share of a provider type that can never
	// be offered: virtual and network-backed providers.
	ErrProviderUnshareable = errors.New("virtual and network-backed providers cannot be shared")
	// ErrProviderOfferedByNetwork marks a delete of a network-backed
	// provider that a network peer still offers.
	ErrProviderOfferedByNetwork = errors.New("a network node still offers this provider; disable it to stop using it")

	// ErrAutoProxyPoolRejected is returned when a provider's plugin type rejects
	// the built-in auto proxy pool.
	ErrAutoProxyPoolRejected = errors.New("auto proxy pool is not allowed for this provider")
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
