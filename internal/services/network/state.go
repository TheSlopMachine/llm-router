package network

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// Offer is what a node advertises for one share. The provider id is the
// pool key: every router serves the offer's models under the same id.
type Offer struct {
	ShareID      string `json:"share_id"`
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	// Upstream names the service behind the provider across routers:
	// "plugin:<author>/<plugin>#<type key>" or "<provider id>@<base URL>"
	// for custom providers.
	Upstream string   `json:"upstream"`
	Models   []string `json:"models"`
	Weight   int      `json:"weight"`
	InFlight int      `json:"in_flight"`
	// Capacity is what the keys have left per model name, or under
	// allModels when it is equal for every model. Models without an entry
	// have no known limit. Older nodes send none and ignore it.
	Capacity map[string]Capacity `json:"capacity,omitempty"`
}

// OpenInvite is an invite a node issued and still honors.
type OpenInvite struct {
	ID        string    `json:"id"`
	PublicKey []byte    `json:"public_key"`
	ExpiresAt time.Time `json:"expires_at"`
}

// NodeState is what a node says about itself. Version grows with every
// publish; the publish time in nanoseconds keeps it growing across restarts.
type NodeState struct {
	NetworkID      string       `json:"network_id"`
	NodeID         string       `json:"node_id"`
	Version        int64        `json:"version"`
	RouterVersion  string       `json:"router_version"`
	Address        string       `json:"address"`
	InboundDialers []string     `json:"inbound_dialers"`
	Links          []string     `json:"links"`
	Offers         []Offer      `json:"offers"`
	CatalogDigest  string       `json:"catalog_digest"`
	OpenInvites    []OpenInvite `json:"open_invites"`
}

// SignedState is a node state as it travels.
type SignedState struct {
	Body      []byte `json:"body"`
	Signature []byte `json:"signature"`
}

func signState(identity Identity, state NodeState) (SignedState, error) {
	body, err := json.Marshal(state)
	if err != nil {
		return SignedState{}, fmt.Errorf("encode node state: %w", err)
	}
	return SignedState{Body: body, Signature: ed25519.Sign(identity.Private, body)}, nil
}

// verifyState decodes a state and checks it against the key of its node.
func verifyState(signed SignedState, networkID string, keyOf func(string) (ed25519.PublicKey, bool)) (NodeState, error) {
	var state NodeState
	if err := json.Unmarshal(signed.Body, &state); err != nil {
		return NodeState{}, fmt.Errorf("decode node state: %w", err)
	}
	if state.NetworkID != networkID {
		return NodeState{}, fmt.Errorf("node state belongs to network %q", state.NetworkID)
	}
	key, ok := keyOf(state.NodeID)
	if !ok {
		return NodeState{}, errors.New("node state comes from a node that is not a member")
	}
	if !ed25519.Verify(key, signed.Body, signed.Signature) {
		return NodeState{}, errors.New("node state signature fails")
	}
	return state, nil
}

// Catalog lists the models of a node's offers by share id. It travels
// apart from node states and is fetched by digest.
type Catalog struct {
	Shares map[string][]models.ModelInfo `json:"shares"`
}

func (catalog Catalog) digest() (string, error) {
	body, err := json.Marshal(catalog)
	if err != nil {
		return "", fmt.Errorf("encode catalog: %w", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
