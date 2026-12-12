package network

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// ProtocolVersion is the link protocol this router speaks. Peers with
// another version refuse the link with a reason the Network page shows.
const ProtocolVersion = 1

// maxFrameBytes bounds one control frame. Catalogs are the largest frames.
const maxFrameBytes = 32 << 20

// Link modes of the handshake.
const (
	linkModeMember = "member"
	linkModeJoin   = "join"
	// linkModeProbe checks that an address answers and ends at once.
	linkModeProbe = "probe"
)

// Stream kinds of StreamOpen frames.
const (
	streamRequest     = "request"
	streamRelay       = "relay"
	streamRelayed     = "relayed"
	streamSync        = "sync"
	streamCatalog     = "catalog"
	streamInviteClaim = "invite_claim"
	streamDialBack    = "dial_back"
)

// Timing of links and sync.
const (
	pingInterval     = 10 * time.Second
	offlineAfter     = 30 * time.Second
	syncInterval     = 10 * time.Second
	offerInterval    = 2 * time.Second
	dialerMemory     = 5 * time.Minute
	redialMinimum    = time.Second
	redialMaximum    = 60 * time.Second
	maxOutboundLinks = 16
	handshakeTimeout = 15 * time.Second
	inviteLifetime   = 24 * time.Hour
)

type hello struct {
	Protocol      int    `json:"protocol"`
	NetworkID     string `json:"network_id"`
	RouterVersion string `json:"router_version"`
	Mode          string `json:"mode"`
}

type helloReply struct {
	Protocol int    `json:"protocol"`
	OK       bool   `json:"ok"`
	Code     string `json:"code,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// streamOpen starts every stream. Target names the node the stream must
// end at. Relayed marks a stream a relay opened for another node.
type streamOpen struct {
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Relayed bool   `json:"relayed"`
}

type joinRequest struct {
	InviteID string `json:"invite_id"`
	// IssuerNodeID comes from the invite code. A member that has not yet
	// seen the issuer's newest state forwards the claim there; the issuer
	// still checks the proof and counts the use.
	IssuerNodeID  string `json:"issuer_node_id"`
	NodePublicKey []byte `json:"node_public_key"`
	NodeName      string `json:"node_name"`
	Proof         []byte `json:"proof"`
}

type joinReply struct {
	OK          bool           `json:"ok"`
	Code        string         `json:"code,omitempty"`
	Reason      string         `json:"reason,omitempty"`
	NetworkName string         `json:"network_name,omitempty"`
	Records     []SignedRecord `json:"records,omitempty"`
	States      []SignedState  `json:"states,omitempty"`
}

// inviteClaim asks the issuer of an invite to admit a joining node. The
// answering member forwards the exporter value of its own session with the
// joining node, so the issuer checks the same proof.
type inviteClaim struct {
	InviteID      string `json:"invite_id"`
	Exporter      []byte `json:"exporter"`
	NodePublicKey []byte `json:"node_public_key"`
	NodeName      string `json:"node_name"`
	Proof         []byte `json:"proof"`
}

type inviteClaimReply struct {
	OK     bool         `json:"ok"`
	Code   string       `json:"code,omitempty"`
	Reason string       `json:"reason,omitempty"`
	Admit  SignedRecord `json:"admit"`
}

type syncDigest struct {
	Roster map[string]int64 `json:"roster"`
	States map[string]int64 `json:"states"`
}

type syncReply struct {
	Records []SignedRecord `json:"records"`
	States  []SignedState  `json:"states"`
	Digest  syncDigest     `json:"digest"`
}

type syncPush struct {
	Records []SignedRecord `json:"records"`
	States  []SignedState  `json:"states"`
}

type catalogRequest struct {
	Digest string `json:"digest"`
}

type catalogReply struct {
	Found   bool    `json:"found"`
	Catalog Catalog `json:"catalog"`
}

type dialBackRequest struct {
	Address string `json:"address"`
}

type dialBackReply struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// writeFrame writes one length-prefixed JSON frame.
func writeFrame(writer io.Writer, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode frame: %w", err)
	}
	if len(payload) > maxFrameBytes {
		return fmt.Errorf("frame holds %d bytes, over the %d limit", len(payload), maxFrameBytes)
	}
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, uint32(len(payload)))
	if _, err := writer.Write(append(header, payload...)); err != nil {
		return fmt.Errorf("write frame: %w", err)
	}
	return nil
}

// readFrame reads one length-prefixed JSON frame into value.
func readFrame(reader io.Reader, value any) error {
	header := make([]byte, 4)
	if _, err := io.ReadFull(reader, header); err != nil {
		return fmt.Errorf("read frame header: %w", err)
	}
	size := binary.BigEndian.Uint32(header)
	if size > maxFrameBytes {
		return fmt.Errorf("frame holds %d bytes, over the %d limit", size, maxFrameBytes)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return fmt.Errorf("read frame: %w", err)
	}
	if err := json.Unmarshal(payload, value); err != nil {
		return fmt.Errorf("decode frame: %w", err)
	}
	return nil
}
