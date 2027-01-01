package luaplugin

import (
	"context"
	"time"
)

// MeterScope identifies the subject of one meter reading.
type MeterScope struct {
	ProviderID   string `json:"provider_id"`
	Meter        string `json:"meter"`
	CredentialID string `json:"credential_id,omitempty"`
	Model        string `json:"model,omitempty"`
	Group        string `json:"group,omitempty"`
	Exit         string `json:"exit,omitempty"`
}

// MeterObservation is what a plugin reports about a meter.
type MeterObservation struct {
	Used      *float64   `json:"used,omitempty"`
	Limit     *float64   `json:"limit,omitempty"`
	Remaining *float64   `json:"remaining,omitempty"`
	Fraction  *float64   `json:"fraction,omitempty"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
	Exhausted bool       `json:"exhausted,omitempty"`
}

// MeterState is the projected state of one meter scope.
type MeterState struct {
	Used       *float64   `json:"used,omitempty"`
	Limit      *float64   `json:"limit,omitempty"`
	Remaining  *float64   `json:"remaining,omitempty"`
	Fraction   *float64   `json:"fraction,omitempty"`
	ResetsAt   *time.Time `json:"resets_at,omitempty"`
	ObservedAt time.Time  `json:"observed_at"`
	Exhausted  bool       `json:"exhausted"`
	// ClosedUntil is set while the scope stays out of routing.
	ClosedUntil *time.Time `json:"closed_until,omitempty"`
}

// Closure is what keeps a credential out of routing.
type Closure struct {
	// Meter is the exhausted meter, or "" for a block.
	Meter string
	// Reason is the title of the meter or the reason of the block.
	Reason string
	// Code is the plugin error code of a block, or "" for a meter or untyped cooldown.
	Code  string
	Until time.Time
}

// BlockScope is what a block closes: a whole credential, or one model or
// meter group of it.
type BlockScope struct {
	ProviderID   string
	CredentialID string
	Model        string
	Group        string
}

// Block is one active block of a credential.
type Block struct {
	// Model and Group are empty when the whole key is closed.
	Model  string    `json:"model,omitempty" example:"llama-3.3-70b-versatile"`
	Group  string    `json:"group,omitempty"`
	Reason string    `json:"reason,omitempty" example:"rate limited"`
	Code   string    `json:"code,omitempty" example:"rate_limit"`
	Until  time.Time `json:"until"`
}

// MeterConsumption is one reply:consume amount.
type MeterConsumption struct {
	Meter  string  `json:"meter"`
	Amount float64 `json:"amount"`
	Model  string  `json:"model,omitempty"`
	Group  string  `json:"group,omitempty"`
}

// UsageRecorder is the usage engine as the plugin runtime sees it.
type UsageRecorder interface {
	Observe(ctx context.Context, scope MeterScope, observation MeterObservation) error
	// Forget drops the stored reading and exhaustion state of one scope.
	Forget(ctx context.Context, scope MeterScope) error
	Meter(ctx context.Context, scope MeterScope) (*MeterState, error)
	// Closed reports what keeps a credential from serving a model, or nil.
	// Without a model it answers for the whole key. It reads memory only.
	Closed(providerID, credentialID, model, group string) *Closure
	// Block closes a credential and returns when it opens again. Without a
	// duration the pause grows with every refusal in a row.
	Block(scope BlockScope, reason, code string, duration time.Duration) time.Time
	Blocks(providerID, credentialID string) []Block
	// ForgetCredentials drops the readings and blocks of credentials.
	ForgetCredentials(ctx context.Context, credentialIDs []string) error
	Convert(amount float64, from, to string) (float64, error)
}
