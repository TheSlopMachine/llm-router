package network

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const invitePrefix = "llmr-invite:1:"

// InviteMember is one member address an invite code lists. Verified is
// false for an address no peer has dialed yet, such as the only node of a
// new network.
type InviteMember struct {
	NodeID   string `json:"node_id"`
	Address  string `json:"address"`
	Verified bool   `json:"verified"`
}

// InviteCode is what the joining operator pastes. Seed is the private seed
// of the one-time invite key; the issuer holds only its public key.
type InviteCode struct {
	NetworkID    string         `json:"network_id"`
	NetworkName  string         `json:"network_name"`
	IssuerNodeID string         `json:"issuer_node_id"`
	IssuerName   string         `json:"issuer_name"`
	Members      []InviteMember `json:"members"`
	InviteID     string         `json:"invite_id"`
	Seed         []byte         `json:"seed"`
}

// Encode renders the code as one pasteable line.
func (code InviteCode) Encode() (string, error) {
	payload, err := json.Marshal(code)
	if err != nil {
		return "", fmt.Errorf("encode invite: %w", err)
	}
	return invitePrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

// ParseInviteCode reads a pasted code.
func ParseInviteCode(text string) (InviteCode, error) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, invitePrefix) {
		return InviteCode{}, errors.New("invite code must start with " + invitePrefix)
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(text, invitePrefix))
	if err != nil {
		return InviteCode{}, fmt.Errorf("decode invite code: %w", err)
	}
	var code InviteCode
	if err := json.Unmarshal(payload, &code); err != nil {
		return InviteCode{}, fmt.Errorf("decode invite code: %w", err)
	}
	if code.NetworkID == "" || code.InviteID == "" || code.IssuerNodeID == "" || len(code.Seed) != ed25519.SeedSize {
		return InviteCode{}, errors.New("invite code misses its network, issuer or key")
	}
	if len(code.Members) == 0 {
		return InviteCode{}, errors.New("invite code lists no member address")
	}
	return code, nil
}

// joinProofMessage is what the joining node signs with the invite key. The
// TLS exporter value binds the proof to one session, so it cannot be
// replayed on another connection.
func joinProofMessage(exporter []byte, nodePublicKey ed25519.PublicKey) []byte {
	message := []byte("llm-router join v1\x00")
	message = append(message, exporter...)
	return append(message, nodePublicKey...)
}

// exporterLabel names the TLS exporter value of join proofs.
const exporterLabel = "llm-router join"
