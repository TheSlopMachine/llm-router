package network

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
)

// syncLoop runs anti-entropy with every neighbor on a timer and soon after
// any local change.
func (rt *runtime) syncLoop() {
	ticker := time.NewTicker(syncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		case <-rt.changed:
		}
		for _, peerID := range rt.linkedPeers() {
			rt.spawn(func() {
				if err := rt.syncWith(rt.ctx, peerID); err != nil {
					rt.service.logger.Debug("Membership sync fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
				}
			})
		}
		rt.fetchMissingCatalogs()
	}
}

func (rt *runtime) digest() syncDigest {
	rt.mutex.RLock()
	roster := rt.roster.digest()
	rt.mutex.RUnlock()
	return syncDigest{Roster: roster, States: rt.stateVersions()}
}

func (rt *runtime) missingRecords(peer map[string]int64) []SignedRecord {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.roster.missing(peer)
}

// syncWith exchanges what each side lacks with one neighbor: digest out,
// reply with the missing records and states plus the neighbor's digest,
// then a push of what the neighbor lacks.
func (rt *runtime) syncWith(ctx context.Context, peerID string) error {
	stream, err := rt.openStream(ctx, peerID, streamSync)
	if err != nil {
		return err
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return err
	}
	if err := writeFrame(stream, rt.digest()); err != nil {
		return err
	}
	var reply syncReply
	if err := readFrame(stream, &reply); err != nil {
		return err
	}
	rt.applyRecords(reply.Records)
	for _, signed := range reply.States {
		rt.applyState(signed, peerID)
	}
	push := syncPush{Records: rt.missingRecords(reply.Digest.Roster), States: rt.newerStates(reply.Digest.States)}
	return writeFrame(stream, push)
}

func (rt *runtime) answerSync(peerID string, stream net.Conn) error {
	if err := stream.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return err
	}
	var digest syncDigest
	if err := readFrame(stream, &digest); err != nil {
		return err
	}
	reply := syncReply{Records: rt.missingRecords(digest.Roster), States: rt.newerStates(digest.States), Digest: rt.digest()}
	if err := writeFrame(stream, reply); err != nil {
		return err
	}
	var push syncPush
	if err := readFrame(stream, &push); err != nil {
		return err
	}
	rt.applyRecords(push.Records)
	for _, signed := range push.States {
		rt.applyState(signed, peerID)
	}
	return nil
}

// fetchCatalog loads a catalog by digest, trying the forwarding neighbor first,
// then the publishing node, then any connected peer.
func (rt *runtime) fetchCatalog(from, owner, digest string) {
	defer func() {
		rt.mutex.Lock()
		delete(rt.fetching, digest)
		rt.mutex.Unlock()
	}()
	candidates := make([]string, 0, 2+len(rt.linkedPeers()))
	seen := map[string]bool{"": true, rt.identity.NodeID: true}
	addCandidate := func(peerID string) {
		if seen[peerID] {
			return
		}
		seen[peerID] = true
		candidates = append(candidates, peerID)
	}
	addCandidate(from)
	addCandidate(owner)
	for _, peerID := range rt.linkedPeers() {
		addCandidate(peerID)
	}
	for _, peerID := range candidates {
		catalog, ok := rt.fetchCatalogFrom(peerID, digest)
		if !ok {
			continue
		}
		rt.mutex.Lock()
		rt.catalogs[digest] = catalog
		// The node may have moved to a newer digest during the fetch.
		rt.dropUnusedCatalogsLocked()
		rt.mutex.Unlock()
		rt.service.offersMoved()
		return
	}
}

func (rt *runtime) fetchCatalogFrom(peerID, digest string) (Catalog, bool) {
	stream, err := rt.openStream(rt.ctx, peerID, streamCatalog)
	if err != nil {
		return Catalog{}, false
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		return Catalog{}, false
	}
	if err := writeFrame(stream, catalogRequest{Digest: digest}); err != nil {
		return Catalog{}, false
	}
	var reply catalogReply
	if err := readFrame(stream, &reply); err != nil || !reply.Found {
		return Catalog{}, false
	}
	computed, err := reply.Catalog.digest()
	if err != nil || computed != digest {
		rt.service.logger.Debug("Catalog digest mismatches", "network_id", rt.id, "peer_node_id", peerID)
		return Catalog{}, false
	}
	return reply.Catalog, true
}

// fetchMissingCatalogs retries any state catalog not yet held locally.
func (rt *runtime) fetchMissingCatalogs() {
	type missingCatalog struct {
		owner  string
		digest string
	}
	rt.mutex.Lock()
	missing := []missingCatalog{}
	for nodeID, entry := range rt.states {
		if nodeID == rt.identity.NodeID {
			continue
		}
		if member, ok := rt.members[nodeID]; !ok || member.Removed {
			continue
		}
		digest := entry.state.CatalogDigest
		if digest == "" {
			continue
		}
		if _, have := rt.catalogs[digest]; have || rt.fetching[digest] {
			continue
		}
		rt.fetching[digest] = true
		missing = append(missing, missingCatalog{owner: nodeID, digest: digest})
	}
	rt.mutex.Unlock()
	for _, item := range missing {
		rt.spawn(func() { rt.fetchCatalog("", item.owner, item.digest) })
	}
}

func (rt *runtime) answerCatalog(stream net.Conn) {
	if err := stream.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		return
	}
	var request catalogRequest
	if err := readFrame(stream, &request); err != nil {
		return
	}
	rt.mutex.RLock()
	catalog, found := rt.catalogs[request.Digest]
	rt.mutex.RUnlock()
	if err := writeFrame(stream, catalogReply{Found: found, Catalog: catalog}); err != nil {
		rt.service.logger.Debug("Catalog answer fails", "network_id", rt.id, "error", err)
	}
}

// answerDialBack dials an address a neighbor claims and reports whether a
// member of this network answers there.
func (rt *runtime) answerDialBack(stream net.Conn) {
	if err := stream.SetDeadline(time.Now().Add(2 * handshakeTimeout)); err != nil {
		return
	}
	var request dialBackRequest
	if err := readFrame(stream, &request); err != nil {
		return
	}
	reply := dialBackReply{OK: true}
	if err := rt.probe(request.Address); err != nil {
		reply = dialBackReply{Reason: err.Error()}
	}
	if err := writeFrame(stream, reply); err != nil {
		rt.service.logger.Debug("Dial back answer fails", "network_id", rt.id, "error", err)
	}
}

// probe dials an address with the probe mode, which proves that a member
// answers there and records this node as one of its dialers.
func (rt *runtime) probe(address string) error {
	ctx, cancel := context.WithTimeout(rt.ctx, handshakeTimeout)
	defer cancel()
	carrier, err := dialCarrier(ctx, ctx, address, rt.id)
	if err != nil {
		return err
	}
	defer carrier.Close()
	_, err = clientHandshake(ctx, carrier, rt.identity, rt.verifyMember, hello{Protocol: ProtocolVersion, NetworkID: rt.id, RouterVersion: rt.service.routerVersion, Mode: linkModeProbe})
	return err
}

// checkReachability asks a neighbor to dial this node's address.
func (rt *runtime) checkReachability(ctx context.Context) error {
	rt.mutex.RLock()
	address := rt.address
	rt.mutex.RUnlock()
	if address == "" {
		return errors.New("this node has no public address")
	}
	peers := rt.linkedPeers()
	if len(peers) == 0 {
		return errors.New("no peer is connected to check from")
	}
	var lastErr error
	for _, peerID := range peers {
		stream, err := rt.openStream(ctx, peerID, streamDialBack)
		if err != nil {
			lastErr = err
			continue
		}
		if err := stream.SetDeadline(time.Now().Add(2 * handshakeTimeout)); err != nil {
			stream.Close()
			return err
		}
		var reply dialBackReply
		err = writeFrame(stream, dialBackRequest{Address: address})
		if err == nil {
			err = readFrame(stream, &reply)
		}
		stream.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if reply.OK {
			return nil
		}
		lastErr = errors.New(reply.Reason)
	}
	return lastErr
}

// serveJoin admits a joining node on a join-mode link. The issuer of the
// invite counts the use and signs the admit; this node forwards the claim
// when it is not the issuer.
func (rt *runtime) serveJoin(ctx context.Context, secure *tls.Conn, joiningKey ed25519.PublicKey) {
	if err := secure.SetDeadline(time.Now().Add(2 * handshakeTimeout)); err != nil {
		return
	}
	var request joinRequest
	if err := readFrame(secure, &request); err != nil {
		return
	}
	reply := rt.admitJoin(ctx, secure, joiningKey, request)
	if err := writeFrame(secure, reply); err != nil {
		rt.service.logger.Debug("Join answer fails", "network_id", rt.id, "error", err)
	}
}

func (rt *runtime) admitJoin(ctx context.Context, secure *tls.Conn, joiningKey ed25519.PublicKey, request joinRequest) joinReply {
	if !ed25519.PublicKey(request.NodePublicKey).Equal(joiningKey) {
		return joinReply{Code: "invite_invalid", Reason: "the join request names another key than the session"}
	}
	connectionState := secure.ConnectionState()
	exporter, err := connectionState.ExportKeyingMaterial(exporterLabel, nil, 32)
	if err != nil {
		return joinReply{Code: "invite_invalid", Reason: "the session exports no keying material"}
	}
	claim := inviteClaim{InviteID: request.InviteID, Exporter: exporter, NodePublicKey: request.NodePublicKey, NodeName: request.NodeName, Proof: request.Proof}
	issuer := rt.issuerOf(request.InviteID)
	if _, member := rt.memberKey(request.IssuerNodeID); issuer == "" && (member || request.IssuerNodeID == rt.identity.NodeID) {
		issuer = request.IssuerNodeID
	}
	var answer inviteClaimReply
	switch issuer {
	case "":
		return joinReply{Code: "invite_expired", Reason: "no member honors this invite"}
	case rt.identity.NodeID:
		answer = rt.claimInvite(ctx, claim)
	default:
		answer = rt.forwardClaim(ctx, issuer, claim)
	}
	if !answer.OK {
		return joinReply{Code: answer.Code, Reason: answer.Reason}
	}
	rt.applyRecords([]SignedRecord{answer.Admit})
	rt.mutex.RLock()
	records := rt.roster.all()
	name := rt.name
	rt.mutex.RUnlock()
	rt.service.logger.Info("Node joins network", "network_id", rt.id, "peer_node_id", NodeIDFor(joiningKey))
	return joinReply{OK: true, NetworkName: name, Records: records, States: rt.signedStates()}
}

// issuerOf returns the node that publishes an open invite.
func (rt *runtime) issuerOf(inviteID string) string {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	for _, invite := range rt.localInvites {
		if invite.ID == inviteID {
			return rt.identity.NodeID
		}
	}
	for nodeID, entry := range rt.states {
		for _, invite := range entry.state.OpenInvites {
			if invite.ID == inviteID {
				return nodeID
			}
		}
	}
	return ""
}

func (rt *runtime) forwardClaim(ctx context.Context, issuer string, claim inviteClaim) inviteClaimReply {
	offline := inviteClaimReply{Code: "invite_issuer_offline", Reason: "the node that issued the invite is offline"}
	stream, err := rt.openStream(ctx, issuer, streamInviteClaim)
	if err != nil {
		return offline
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return offline
	}
	if err := writeFrame(stream, claim); err != nil {
		return offline
	}
	var reply inviteClaimReply
	if err := readFrame(stream, &reply); err != nil {
		return offline
	}
	return reply
}

func (rt *runtime) answerInviteClaim(peerID string, stream net.Conn) {
	if err := stream.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return
	}
	var claim inviteClaim
	if err := readFrame(stream, &claim); err != nil {
		return
	}
	reply := rt.claimInvite(rt.ctx, claim)
	if err := writeFrame(stream, reply); err != nil {
		rt.service.logger.Debug("Invite claim answer fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
	}
}

// claimInvite checks a join proof against an invite this node issued,
// takes one use and signs the admit.
func (rt *runtime) claimInvite(ctx context.Context, claim inviteClaim) inviteClaimReply {
	invites, err := rt.service.store.invites(ctx, rt.id)
	if err != nil {
		return inviteClaimReply{Code: "invite_issuer_offline", Reason: "the issuer cannot read its invites"}
	}
	var publicKey ed25519.PublicKey
	for _, invite := range invites {
		if invite.ID == claim.InviteID {
			publicKey = invite.PublicKey
		}
	}
	if publicKey == nil {
		return inviteClaimReply{Code: "invite_expired", Reason: "the invite expired or was revoked"}
	}
	nodeKey := ed25519.PublicKey(claim.NodePublicKey)
	if len(nodeKey) != ed25519.PublicKeySize || !ed25519.Verify(publicKey, joinProofMessage(claim.Exporter, nodeKey), claim.Proof) {
		return inviteClaimReply{Code: "invite_invalid", Reason: "the invite proof fails"}
	}
	if _, err := rt.service.store.consumeInvite(ctx, rt.id, claim.InviteID, time.Now()); err != nil {
		return claimFailure(err)
	}
	rt.markOffersDirty()
	admit, err := rt.signOwnRecord(ctx, func(int64) RosterRecord {
		return RosterRecord{Action: RosterAdmit, SubjectNodeID: NodeIDFor(nodeKey), SubjectPublicKey: nodeKey, SubjectName: claim.NodeName}
	})
	if err != nil {
		return inviteClaimReply{Code: "invite_issuer_offline", Reason: "the issuer cannot sign the admit"}
	}
	return inviteClaimReply{OK: true, Admit: admit}
}

func claimFailure(err error) inviteClaimReply {
	switch {
	case errors.Is(err, apierrors.ErrInviteUsed):
		return inviteClaimReply{Code: "invite_used", Reason: "the invite was already used"}
	case errors.Is(err, apierrors.ErrInviteExpired):
		return inviteClaimReply{Code: "invite_expired", Reason: "the invite expired or was revoked"}
	default:
		return inviteClaimReply{Code: "invite_issuer_offline", Reason: "the issuer cannot count the use"}
	}
}

// dialJoin runs the join exchange with one member address.
func dialJoin(ctx context.Context, address, networkID, memberID, inviteID, issuerID string, identity Identity, inviteKey ed25519.PrivateKey, nodeName string) (joinReply, error) {
	carrier, err := dialCarrier(ctx, ctx, address, networkID)
	if err != nil {
		return joinReply{}, err
	}
	defer carrier.Close()
	secure, err := clientHandshake(ctx, carrier, identity, verifyNode(memberID), hello{Protocol: ProtocolVersion, NetworkID: networkID, Mode: linkModeJoin})
	if err != nil {
		return joinReply{}, err
	}
	connectionState := secure.ConnectionState()
	exporter, err := connectionState.ExportKeyingMaterial(exporterLabel, nil, 32)
	if err != nil {
		return joinReply{}, err
	}
	request := joinRequest{InviteID: inviteID, IssuerNodeID: issuerID, NodePublicKey: identity.Public, NodeName: nodeName, Proof: ed25519.Sign(inviteKey, joinProofMessage(exporter, identity.Public))}
	return exchangeJoin(secure, request)
}

func exchangeJoin(secure *tls.Conn, request joinRequest) (joinReply, error) {
	if err := secure.SetDeadline(time.Now().Add(3 * handshakeTimeout)); err != nil {
		return joinReply{}, err
	}
	if err := writeFrame(secure, request); err != nil {
		return joinReply{}, err
	}
	var reply joinReply
	if err := readFrame(secure, &reply); err != nil {
		return joinReply{}, err
	}
	return reply, nil
}
