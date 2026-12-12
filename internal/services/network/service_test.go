package network

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestServiceLifecycleValidationAndErrors(t *testing.T) {
	ctx := context.Background()
	node := newTestNode(t, "alpha", false)

	// Create validation: empty name and overlong name.
	if _, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "   "}); err == nil {
		t.Fatal("empty network name must fail")
	}
	if _, err := node.service.Create(ctx, models.NetworkCreateInput{Name: strings.Repeat("x", 101)}); err == nil {
		t.Fatal("overlong network name must fail")
	}

	first, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha-2"})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if second.Slug != "lab-2" {
		t.Fatalf("second.Slug = %q, want lab-2", second.Slug)
	}

	listed, err := node.service.List(ctx)
	if err != nil || len(listed) != 2 {
		t.Fatalf("List = %+v, err=%v", listed, err)
	}
	if _, err := node.service.Get(ctx, "missing"); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("Get missing = %v, want ErrNotFound", err)
	}

	// CreateInvite requires at least one member with an address.
	if _, err := node.service.CreateInvite(ctx, first.ID, models.NetworkInviteInput{}); !errors.Is(err, apierrors.ErrNetworkNoReachableMember) {
		t.Fatalf("CreateInvite without address = %v, want ErrNetworkNoReachableMember", err)
	}

	// Update: invalid address, no-op empty update, rename + address change.
	badAddr := "ftp://invalid"
	if _, err := node.service.Update(ctx, first.ID, models.NetworkUpdateInput{PublicAddress: &badAddr}); err == nil {
		t.Fatal("invalid public address must fail")
	}
	if _, err := node.service.Update(ctx, first.ID, models.NetworkUpdateInput{}); err != nil {
		t.Fatalf("empty Update failed: %v", err)
	}
	newName := "alpha-renamed"
	goodAddr := "https://alpha.example"
	updated, err := node.service.Update(ctx, first.ID, models.NetworkUpdateInput{NodeName: &newName, PublicAddress: &goodAddr})
	if err != nil || updated.NodeName != newName || updated.PublicAddress != goodAddr {
		t.Fatalf("Update = %+v, err=%v", updated, err)
	}

	// Multi-use invite, PreviewInvite, and RevokeInvite.
	inv, err := node.service.CreateInvite(ctx, first.ID, models.NetworkInviteInput{SingleUse: false})
	if err != nil || !inv.Unverified {
		t.Fatalf("CreateInvite = %+v, err=%v", inv, err)
	}
	preview, err := node.service.PreviewInvite(inv.Code)
	if err != nil || preview.NetworkName != "Lab" || preview.Addresses != 1 {
		t.Fatalf("PreviewInvite = %+v, err=%v", preview, err)
	}
	if _, err := node.service.PreviewInvite("invalid"); !errors.Is(err, apierrors.ErrInviteInvalid) {
		t.Fatalf("PreviewInvite invalid = %v", err)
	}
	if err := node.service.RevokeInvite(ctx, first.ID, inv.ID); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if err := node.service.RevokeInvite(ctx, first.ID, inv.ID); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("RevokeInvite missing = %v, want ErrNotFound", err)
	}

	// RemoveMember: self rejected, unknown rejected.
	if err := node.service.RemoveMember(ctx, first.ID, first.NodeID); err == nil {
		t.Fatal("RemoveMember self must fail")
	}
	if err := node.service.RemoveMember(ctx, first.ID, "missing-node"); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("RemoveMember missing = %v, want ErrNotFound", err)
	}

	// Join errors and joinFailure mapping.
	if _, err := node.service.Join(ctx, models.NetworkJoinInput{Invite: inv.Code}); !errors.Is(err, apierrors.ErrNetworkAlreadyJoined) {
		t.Fatalf("Join already joined = %v", err)
	}
	if _, err := node.service.Join(ctx, models.NetworkJoinInput{Invite: "bad"}); !errors.Is(err, apierrors.ErrInviteInvalid) {
		t.Fatalf("Join invalid = %v", err)
	}
	for code, want := range map[string]error{
		"invite_expired":            apierrors.ErrInviteExpired,
		"invite_used":               apierrors.ErrInviteUsed,
		"invite_issuer_offline":     apierrors.ErrInviteIssuerOffline,
		"network_protocol_mismatch": apierrors.ErrNetworkProtocolMismatch,
		"unknown":                   apierrors.ErrInviteInvalid,
	} {
		if err := joinFailure(code, "reason"); !errors.Is(err, want) {
			t.Errorf("joinFailure(%q) = %v, want %v", code, err, want)
		}
	}

	// Leave unknown fails; leaving first succeeds.
	if err := node.service.Leave(ctx, "missing"); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("Leave missing = %v, want ErrNotFound", err)
	}
	if err := node.service.Leave(ctx, first.ID); err != nil {
		t.Fatalf("Leave first: %v", err)
	}
}

func TestHandleLinkRefusalsAndRuntimeState(t *testing.T) {
	node := newTestNode(t, "alpha", true)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	networkRuntime := node.service.runtime(networkID)

	// HandleLink returns 404 for unknown network.
	req := httptest.NewRequest(http.MethodGet, LinkPath+"?network=unknown", nil)
	rec := httptest.NewRecorder()
	node.service.HandleLink(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown network HandleLink status = %d, want 404", rec.Code)
	}

	// applyState validation: bad signature, non-member, stale version, self from peer.
	peer := mustIdentity(t)
	networkRuntime.mutex.Lock()
	networkRuntime.members[peer.NodeID] = &Member{NodeID: peer.NodeID, PublicKey: peer.Public, Name: "peer"}
	networkRuntime.mutex.Unlock()

	validSigned, err := signState(peer, NodeState{NetworkID: networkID, NodeID: peer.NodeID, Version: 10, Address: "https://peer.example"})
	if err != nil {
		t.Fatalf("signState: %v", err)
	}
	if !networkRuntime.applyState(validSigned, peer.NodeID) {
		t.Fatal("valid state rejected")
	}
	// Stale/equal version rejected.
	if networkRuntime.applyState(validSigned, peer.NodeID) {
		t.Fatal("duplicate version accepted")
	}
	// Self state from peer rejected.
	selfSigned, _ := signState(networkRuntime.identity, NodeState{NetworkID: networkID, NodeID: networkRuntime.identity.NodeID, Version: 999999999999999999})
	if networkRuntime.applyState(selfSigned, peer.NodeID) {
		t.Fatal("self state from peer accepted")
	}
	// Wrong network rejected.
	wrongNet, _ := signState(peer, NodeState{NetworkID: "other", NodeID: peer.NodeID, Version: 20})
	if networkRuntime.applyState(wrongNet, peer.NodeID) {
		t.Fatal("wrong network state accepted")
	}
	// Non-member rejected.
	stranger := mustIdentity(t)
	strangerSigned, _ := signState(stranger, NodeState{NetworkID: networkID, NodeID: stranger.NodeID, Version: 1})
	if networkRuntime.applyState(strangerSigned, stranger.NodeID) {
		t.Fatal("stranger state accepted")
	}

	// memberViews problem flags: protocol_mismatch and conflicting_records.
	networkRuntime.mutex.Lock()
	networkRuntime.problems[peer.NodeID] = "protocol_mismatch"
	networkRuntime.members[peer.NodeID].Faulty = true
	networkRuntime.mutex.Unlock()
	view := node.memberView(t, networkID, peer.NodeID)
	if view.Problem != "conflicting_records" {
		t.Fatalf("Problem = %q, want conflicting_records", view.Problem)
	}
}

func TestProtocolFramesAndIdentityErrors(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeFrame(&buffer, hello{Protocol: ProtocolVersion, NetworkID: "n1", Mode: linkModeMember}); err != nil {
		t.Fatalf("writeFrame: %v", err)
	}
	var decoded hello
	if err := readFrame(&buffer, &decoded); err != nil || decoded.NetworkID != "n1" {
		t.Fatalf("readFrame = %+v, err=%v", decoded, err)
	}
	if err := readFrame(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff}), &decoded); err == nil {
		t.Fatal("oversized frame header must fail")
	}
	if _, err := identityFromSeed(make([]byte, ed25519.SeedSize-1)); err == nil {
		t.Fatal("short seed must fail")
	}
}
