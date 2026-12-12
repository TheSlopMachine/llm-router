package network

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
)

func TestInviteCodeRoundTrip(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	code := InviteCode{NetworkID: "network", NetworkName: "lab", IssuerNodeID: "issuer", IssuerName: "box", Members: []InviteMember{{NodeID: "issuer", Address: "https://box.example", Verified: false}}, InviteID: "invite", Seed: seed}
	text, err := code.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.HasPrefix(text, invitePrefix) {
		t.Fatalf("code %q misses the prefix", text)
	}
	parsed, err := ParseInviteCode("  " + text + "\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !equalJSON(parsed, code) {
		t.Fatalf("parsed %+v, want %+v", parsed, code)
	}
}

func TestInviteCodeRejectsBrokenInput(t *testing.T) {
	for _, text := range []string{"", "llmr-invite:2:abc", invitePrefix + "!!!", invitePrefix + "e30"} {
		if _, err := ParseInviteCode(text); err == nil {
			t.Errorf("ParseInviteCode(%q) succeeds, want an error", text)
		}
	}
}

func TestJoinProofBindsSession(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	node := mustIdentity(t)
	proof := ed25519.Sign(private, joinProofMessage([]byte("session one"), node.Public))
	if !ed25519.Verify(public, joinProofMessage([]byte("session one"), node.Public), proof) {
		t.Fatal("proof fails on its own session")
	}
	if ed25519.Verify(public, joinProofMessage([]byte("session two"), node.Public), proof) {
		t.Fatal("proof verifies on another session")
	}
	other := mustIdentity(t)
	if ed25519.Verify(public, joinProofMessage([]byte("session one"), other.Public), proof) {
		t.Fatal("proof verifies for another node key")
	}
}

func TestNodeIDDerivesFromKey(t *testing.T) {
	identity := mustIdentity(t)
	if len(identity.NodeID) != 26 || identity.NodeID != NodeIDFor(identity.Public) {
		t.Fatalf("node id %q does not derive from the key", identity.NodeID)
	}
	restored, err := identityFromSeed(identity.Private.Seed())
	if err != nil || restored.NodeID != identity.NodeID {
		t.Fatalf("restored node id %q, err %v", restored.NodeID, err)
	}
}

func TestLinkURL(t *testing.T) {
	cases := map[string]string{
		"https://router.example.com":      "wss://router.example.com/cluster/link?network=n",
		"http://10.0.0.2:8080/":           "ws://10.0.0.2:8080/cluster/link?network=n",
		"https://example.com/llm-router/": "wss://example.com/llm-router/cluster/link?network=n",
	}
	for address, want := range cases {
		got, err := linkURL(address, "n")
		if err != nil || got != want {
			t.Errorf("linkURL(%q) = %q, %v; want %q", address, got, err, want)
		}
	}
	if _, err := linkURL("router.example.com", "n"); err == nil {
		t.Error("an address without a scheme is accepted")
	}
	if got, err := NormalizeAddress("  https://router.example.com/  "); err != nil || got != "https://router.example.com" {
		t.Errorf("NormalizeAddress = %q, %v", got, err)
	}
	if got, err := NormalizeAddress("   "); err != nil || got != "" {
		t.Errorf("NormalizeAddress empty = %q, %v", got, err)
	}
	if _, err := NormalizeAddress("ftp://router.example.com"); err == nil {
		t.Error("NormalizeAddress accepted ftp")
	}
}
