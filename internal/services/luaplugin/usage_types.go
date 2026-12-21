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
}

// Exhaustion names the meter that keeps a scope out of routing.
type Exhaustion struct {
	Meter    string
	Title    string
	ResetsAt time.Time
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
	Meter(ctx context.Context, scope MeterScope) (*MeterState, error)
	// Exhausted reports the first exhausted skip meter covering a
	// credential for a model, or nil. It reads an in-memory index.
	Exhausted(providerID, credentialID, model, group string) *Exhaustion
	Convert(amount float64, from, to string) (float64, error)
}
