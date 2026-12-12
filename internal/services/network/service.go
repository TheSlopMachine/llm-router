package network

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/healthcheck"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"github.com/google/uuid"
)

const healthUnhealthy = string(luaplugin.HealthUnhealthy)

// Dependencies are the services the network service reads.
type Dependencies struct {
	Database      *db.Database
	Providers     *provider.GormService
	Credentials   *credential.GormService
	Health        *healthcheck.GormService
	ModelInfo     *modelinfo.GormService
	RouterVersion string
	Logger        *slog.Logger
}

// Service owns every membership of this router.
type Service struct {
	store         store
	providers     *provider.GormService
	credentials   *credential.GormService
	health        *healthcheck.GormService
	modelInfo     *modelinfo.GormService
	routerVersion string
	logger        *slog.Logger

	mutex       sync.RWMutex
	runtimes    map[string]*runtime
	peerAPI     http.Handler
	catalogSums map[string]string
	ctx         context.Context
	cancel      context.CancelFunc
}

// New builds the service. Start loads the memberships.
func New(dependencies Dependencies) *Service {
	logger := dependencies.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		store:         store{database: dependencies.Database},
		providers:     dependencies.Providers,
		credentials:   dependencies.Credentials,
		health:        dependencies.Health,
		modelInfo:     dependencies.ModelInfo,
		routerVersion: dependencies.RouterVersion,
		logger:        logger,
		runtimes:      map[string]*runtime{},
		catalogSums:   map[string]string{},
		ctx:           ctx,
		cancel:        cancel,
	}
}

// SetPeerHandler installs the handler that serves peer requests: the
// stateless /v1 routes. It is set after construction because the /v1
// handler depends on the router, which depends on the network provider.
func (s *Service) SetPeerHandler(handler http.Handler) {
	s.mutex.Lock()
	s.peerAPI = handler
	s.mutex.Unlock()
}

func (s *Service) peerHandler() http.Handler {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.peerAPI
}

// Start loads every membership and starts its links.
func (s *Service) Start(ctx context.Context) error {
	rows, err := s.store.networks(ctx)
	if err != nil {
		return fmt.Errorf("load networks: %w", err)
	}
	for _, row := range rows {
		if _, err := s.providers.EnsureNetworkProvider(ctx, row.Slug, row.Name, row.ID); err != nil {
			return fmt.Errorf("ensure network provider: %w", err)
		}
		if err := s.startRuntime(ctx, row); err != nil {
			s.logger.Error("Network start fails", "network_id", row.ID, "error", err)
		}
	}
	return nil
}

// Stop closes every link.
func (s *Service) Stop() {
	s.mutex.Lock()
	runtimes := make([]*runtime, 0, len(s.runtimes))
	for _, rt := range s.runtimes {
		runtimes = append(runtimes, rt)
	}
	s.runtimes = map[string]*runtime{}
	s.mutex.Unlock()
	for _, rt := range runtimes {
		rt.stop()
	}
	s.cancel()
}

func (s *Service) startRuntime(ctx context.Context, row record.Network) error {
	seed, err := decodeSeed(row.PrivateKey)
	if err != nil {
		return err
	}
	identity, err := identityFromSeed(seed)
	if err != nil {
		return err
	}
	records, err := s.store.records(ctx, row.ID)
	if err != nil {
		return err
	}
	states, err := s.store.states(ctx, row.ID)
	if err != nil {
		return err
	}
	rt, err := newRuntime(s, row, identity, records, states)
	if err != nil {
		return err
	}
	if err := rt.publishLocalState(ctx); err != nil {
		rt.cancel()
		return err
	}
	s.mutex.Lock()
	s.runtimes[row.ID] = rt
	s.mutex.Unlock()
	rt.start()
	return nil
}

func (s *Service) runtime(networkID string) *runtime {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.runtimes[networkID]
}

func (s *Service) runtimeByProvider(providerID string) *runtime {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	for _, rt := range s.runtimes {
		if rt.providerID == providerID {
			return rt
		}
	}
	return nil
}

// requireMember returns the runtime of a network this node is still in.
func (s *Service) requireMember(networkID string) (*runtime, error) {
	rt := s.runtime(networkID)
	if rt == nil {
		return nil, apierrors.NewNotFoundError("network", networkID)
	}
	if rt.isRemoved() {
		return nil, apierrors.ErrNetworkNodeRemoved
	}
	return rt, nil
}

func (s *Service) offersChanged(networkID string) {
	if rt := s.runtime(networkID); rt != nil {
		rt.markOffersDirty()
	}
}

// catalogChanged drops the cached model list of the network provider when
// the merged catalog changed, so the 1 h model cache never delays it.
func (s *Service) catalogChanged(rt *runtime) {
	merged := rt.mergedModels()
	names := make([]string, 0, len(merged))
	for _, info := range merged {
		names = append(names, info.Name+"\x00"+info.Description)
	}
	signature := strings.Join(names, "\n")
	s.mutex.Lock()
	unchanged := s.catalogSums[rt.providerID] == signature
	s.catalogSums[rt.providerID] = signature
	s.mutex.Unlock()
	if unchanged {
		return
	}
	if providerInstance, err := s.providers.Get(rt.ctx, rt.providerID); err == nil {
		if autoSync, _ := providerInstance.Config[provider.ModelsAutoSyncKey].(bool); !autoSync {
			return
		}
	}
	if err := s.modelInfo.InvalidateProvider(rt.ctx, rt.providerID); err != nil {
		s.logger.Debug("Network model cache invalidation fails", "network_id", rt.id, "provider_id", rt.providerID, "error", err)
	}
}

// uniqueSlug returns a provider-safe slug that no local network uses.
func (s *Service) uniqueSlug(ctx context.Context, name string) (string, error) {
	base := util.SlugifyOrDefault(name, "network")
	candidate := base
	for counter := 2; ; counter++ {
		_, err := s.store.networkBySlug(ctx, candidate)
		if errors.Is(err, apierrors.ErrNotFound) {
			if _, err := s.providers.Get(ctx, provider.NetworkProviderID(candidate)); errors.Is(err, apierrors.ErrNotFound) {
				return candidate, nil
			}
		} else if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d", base, counter)
	}
}

func cleanName(value, field string, fallback string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = fallback
	}
	if value == "" {
		return "", apierrors.NewValidationError(field, "is required")
	}
	if len(value) > 100 {
		return "", apierrors.NewValidationError(field, "must be 100 characters or less")
	}
	return value, nil
}

// Create founds a network with this router as its only member.
func (s *Service) Create(ctx context.Context, input models.NetworkCreateInput) (*models.NetworkView, error) {
	name, err := cleanName(input.Name, "name", "")
	if err != nil {
		return nil, err
	}
	nodeName, err := cleanName(input.NodeName, "node_name", defaultNodeName())
	if err != nil {
		return nil, err
	}
	identity, err := newIdentity()
	if err != nil {
		return nil, err
	}
	genesis, err := signRecord(identity, RosterRecord{
		NetworkName:      name,
		SignerNodeID:     identity.NodeID,
		SignerSequence:   1,
		Action:           RosterAdmit,
		SubjectNodeID:    identity.NodeID,
		SubjectPublicKey: identity.Public,
		SubjectName:      nodeName,
		CreatedAt:        time.Now().UTC(),
	})
	if err != nil {
		return nil, err
	}
	slug, err := s.uniqueSlug(ctx, name)
	if err != nil {
		return nil, err
	}
	row := record.Network{
		ID:         digestOf(genesis.Body),
		Name:       name,
		Slug:       slug,
		NodeID:     identity.NodeID,
		NodeName:   nodeName,
		PrivateKey: encodeSeed(identity.Private.Seed()),
		Sequence:   1,
		JoinedAt:   util.Now(),
	}
	if err := s.store.createNetwork(ctx, row, []SignedRecord{genesis}); err != nil {
		return nil, err
	}
	if _, err := s.providers.EnsureNetworkProvider(ctx, slug, name, row.ID); err != nil {
		return nil, err
	}
	if err := s.startRuntime(ctx, row); err != nil {
		return nil, err
	}
	s.logger.Info("Network created", "network_id", row.ID, "node_id", identity.NodeID)
	return s.Get(ctx, row.ID)
}

// PreviewInvite reads what a pasted invite code says.
func (s *Service) PreviewInvite(code string) (*models.NetworkInvitePreview, error) {
	parsed, err := ParseInviteCode(code)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", apierrors.ErrInviteInvalid, err.Error())
	}
	return &models.NetworkInvitePreview{NetworkName: parsed.NetworkName, IssuerName: parsed.IssuerName, Addresses: len(parsed.Members)}, nil
}

// Join enters a network with an invite code. It tries every listed address,
// verified ones first, and stops at the first answer a member gives.
func (s *Service) Join(ctx context.Context, input models.NetworkJoinInput) (*models.NetworkView, error) {
	code, err := ParseInviteCode(input.Invite)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", apierrors.ErrInviteInvalid, err.Error())
	}
	if s.runtime(code.NetworkID) != nil {
		return nil, apierrors.ErrNetworkAlreadyJoined
	}
	nodeName, err := cleanName(input.NodeName, "node_name", defaultNodeName())
	if err != nil {
		return nil, err
	}
	identity, err := newIdentity()
	if err != nil {
		return nil, err
	}
	inviteKey := ed25519.NewKeyFromSeed(code.Seed)
	members := append([]InviteMember(nil), code.Members...)
	sort.SliceStable(members, func(i, j int) bool { return members[i].Verified && !members[j].Verified })
	var reply joinReply
	answered := false
	var lastErr error
	for _, member := range members {
		reply, err = dialJoin(ctx, member.Address, code.NetworkID, member.NodeID, code.InviteID, code.IssuerNodeID, identity, inviteKey, nodeName)
		if err != nil {
			var refusal *handshakeError
			if errors.As(err, &refusal) && refusal.code == "network_protocol_mismatch" {
				return nil, apierrors.ErrNetworkProtocolMismatch
			}
			lastErr = err
			s.logger.Debug("Network join dial fails", "network_id", code.NetworkID, "peer_node_id", member.NodeID, "error", err)
			continue
		}
		answered = true
		break
	}
	if !answered {
		return nil, fmt.Errorf("%w: %v", apierrors.ErrInviteUnreachable, lastErr)
	}
	if !reply.OK {
		return nil, joinFailure(reply.Code, reply.Reason)
	}
	roster := newRoster(code.NetworkID)
	for _, signed := range reply.Records {
		if _, err := roster.add(signed); err != nil {
			return nil, fmt.Errorf("%w: %s", apierrors.ErrInviteInvalid, err.Error())
		}
	}
	derived, err := roster.members()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", apierrors.ErrInviteInvalid, err.Error())
	}
	if member, ok := derived[identity.NodeID]; !ok || member.Removed {
		return nil, fmt.Errorf("%w: the network did not admit this node", apierrors.ErrInviteInvalid)
	}
	name := roster.networkName()
	slug, err := s.uniqueSlug(ctx, name)
	if err != nil {
		return nil, err
	}
	row := record.Network{
		ID:         code.NetworkID,
		Name:       name,
		Slug:       slug,
		NodeID:     identity.NodeID,
		NodeName:   nodeName,
		PrivateKey: encodeSeed(identity.Private.Seed()),
		JoinedAt:   util.Now(),
	}
	if err := s.store.createNetwork(ctx, row, reply.Records); err != nil {
		return nil, err
	}
	for _, signed := range reply.States {
		state, err := verifyState(signed, code.NetworkID, func(nodeID string) (ed25519.PublicKey, bool) {
			member, ok := derived[nodeID]
			if !ok || member.Removed {
				return nil, false
			}
			return member.PublicKey, true
		})
		if err != nil {
			continue
		}
		if err := s.store.putState(ctx, code.NetworkID, state.NodeID, signed); err != nil {
			return nil, err
		}
	}
	if _, err := s.providers.EnsureNetworkProvider(ctx, slug, name, row.ID); err != nil {
		return nil, err
	}
	if err := s.startRuntime(ctx, row); err != nil {
		return nil, err
	}
	s.logger.Info("Network joined", "network_id", row.ID, "node_id", identity.NodeID)
	return s.Get(ctx, row.ID)
}

func joinFailure(code, reason string) error {
	switch code {
	case "invite_expired":
		return apierrors.ErrInviteExpired
	case "invite_used":
		return apierrors.ErrInviteUsed
	case "invite_issuer_offline":
		return apierrors.ErrInviteIssuerOffline
	case "network_protocol_mismatch":
		return apierrors.ErrNetworkProtocolMismatch
	default:
		return fmt.Errorf("%w: %s", apierrors.ErrInviteInvalid, reason)
	}
}

// Update renames this node or changes its public address.
func (s *Service) Update(ctx context.Context, networkID string, input models.NetworkUpdateInput) (*models.NetworkView, error) {
	rt, err := s.requireMember(networkID)
	if err != nil {
		return nil, err
	}
	fields := map[string]any{}
	var rename string
	if input.NodeName != nil {
		rename, err = cleanName(*input.NodeName, "node_name", "")
		if err != nil {
			return nil, err
		}
		fields["node_name"] = rename
	}
	var address string
	if input.PublicAddress != nil {
		address, err = NormalizeAddress(*input.PublicAddress)
		if err != nil {
			return nil, apierrors.NewValidationError("public_address", err.Error())
		}
		fields["public_address"] = address
	}
	if len(fields) == 0 {
		return s.Get(ctx, networkID)
	}
	if err := s.store.updateNetworkFields(ctx, networkID, fields); err != nil {
		return nil, err
	}
	rt.mutex.Lock()
	if input.NodeName != nil {
		rt.nodeName = rename
	}
	if input.PublicAddress != nil {
		if rt.address != address {
			rt.inboundDialers = map[string]time.Time{}
		}
		rt.address = address
	}
	rt.mutex.Unlock()
	if input.NodeName != nil {
		if _, err := rt.signOwnRecord(ctx, func(int64) RosterRecord {
			return RosterRecord{Action: RosterRename, SubjectNodeID: rt.identity.NodeID, SubjectName: rename}
		}); err != nil {
			return nil, err
		}
	}
	if err := rt.publishLocalState(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, networkID)
}

// CheckReachability asks a connected peer to dial this node's address.
func (s *Service) CheckReachability(ctx context.Context, networkID string) (*models.NetworkReachability, error) {
	rt, err := s.requireMember(networkID)
	if err != nil {
		return nil, err
	}
	checker, err := rt.checkReachability(ctx)
	if err != nil {
		return &models.NetworkReachability{Reason: err.Error()}, nil
	}
	rt.markOffersDirty()
	return &models.NetworkReachability{Reachable: true, Checker: rt.memberName(checker)}, nil
}

// RemoveMember ends another member's membership.
func (s *Service) RemoveMember(ctx context.Context, networkID, nodeID string) error {
	rt, err := s.requireMember(networkID)
	if err != nil {
		return err
	}
	if nodeID == rt.identity.NodeID {
		return apierrors.NewValidationError("node_id", "leave the network to remove this node")
	}
	rt.mutex.RLock()
	member, ok := rt.members[nodeID]
	accepted := rt.roster.highestSequence(nodeID)
	rt.mutex.RUnlock()
	if !ok || member.Removed {
		return apierrors.NewNotFoundError("member", nodeID)
	}
	if _, err := rt.signOwnRecord(ctx, func(int64) RosterRecord {
		return RosterRecord{Action: RosterRemove, SubjectNodeID: nodeID, AcceptedSequence: accepted}
	}); err != nil {
		return err
	}
	s.logger.Info("Network member removed", "network_id", networkID, "peer_node_id", nodeID)
	return nil
}

// Leave signs this node's removal, tells the neighbors and deletes the
// membership with its key and its network provider.
func (s *Service) Leave(ctx context.Context, networkID string) error {
	rt := s.runtime(networkID)
	if rt == nil {
		return apierrors.NewNotFoundError("network", networkID)
	}
	if !rt.isRemoved() {
		if _, err := rt.signOwnRecord(ctx, func(sequence int64) RosterRecord {
			return RosterRecord{Action: RosterRemove, SubjectNodeID: rt.identity.NodeID, AcceptedSequence: sequence}
		}); err != nil {
			return err
		}
		pushContext, cancel := context.WithTimeout(ctx, 5*time.Second)
		var group sync.WaitGroup
		for _, peerID := range rt.linkedPeers() {
			group.Add(1)
			go func() {
				defer group.Done()
				if err := rt.syncWith(pushContext, peerID); err != nil {
					s.logger.Debug("Membership sync fails", "network_id", networkID, "peer_node_id", peerID, "error", err)
				}
			}()
		}
		group.Wait()
		cancel()
	}
	s.mutex.Lock()
	delete(s.runtimes, networkID)
	delete(s.catalogSums, rt.providerID)
	s.mutex.Unlock()
	rt.stop()
	if err := s.providers.Delete(ctx, rt.providerID); err != nil && !errors.Is(err, apierrors.ErrNotFound) {
		return err
	}
	if err := s.store.deleteNetwork(ctx, networkID); err != nil {
		return err
	}
	s.logger.Info("Network left", "network_id", networkID)
	return nil
}

// CreateInvite issues an invite. The code carries every member address,
// verified or not; at least one member must have an address.
func (s *Service) CreateInvite(ctx context.Context, networkID string, input models.NetworkInviteInput) (*models.NetworkInviteCreated, error) {
	rt, err := s.requireMember(networkID)
	if err != nil {
		return nil, err
	}
	rt.mutex.RLock()
	addresses := []InviteMember{}
	for nodeID, member := range rt.members {
		if member.Removed {
			continue
		}
		address := ""
		if nodeID == rt.identity.NodeID {
			address = rt.address
		} else if entry, ok := rt.states[nodeID]; ok {
			address = entry.state.Address
		}
		if address != "" {
			addresses = append(addresses, InviteMember{NodeID: nodeID, Address: address, Verified: rt.reachableLocked(nodeID)})
		}
	}
	name := rt.name
	issuerName := rt.nodeName
	rt.mutex.RUnlock()
	if len(addresses) == 0 {
		return nil, apierrors.ErrNetworkNoReachableMember
	}
	sort.Slice(addresses, func(i, j int) bool { return addresses[i].NodeID < addresses[j].NodeID })
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, fmt.Errorf("generate invite key: %w", err)
	}
	inviteKey := ed25519.NewKeyFromSeed(seed)
	public, ok := inviteKey.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("invite key has no ed25519 public key")
	}
	uses := 1
	if !input.SingleUse {
		uses = 1000
	}
	now := util.Now()
	row := record.NetworkInvite{ID: uuid.NewString(), NetworkID: networkID, PublicKey: public, UsesLeft: uses, ExpiresAt: now.Add(inviteLifetime), CreatedAt: now}
	if err := s.store.createInvite(ctx, row); err != nil {
		return nil, err
	}
	code, err := InviteCode{
		NetworkID:    networkID,
		NetworkName:  name,
		IssuerNodeID: rt.identity.NodeID,
		IssuerName:   issuerName,
		Members:      addresses,
		InviteID:     row.ID,
		Seed:         seed,
	}.Encode()
	if err != nil {
		return nil, err
	}
	unverified := true
	for _, address := range addresses {
		if address.Verified {
			unverified = false
		}
	}
	rt.markOffersDirty()
	s.logger.Info("Network invite created", "network_id", networkID)
	return &models.NetworkInviteCreated{ID: row.ID, Code: code, ExpiresAt: row.ExpiresAt, Unverified: unverified}, nil
}

// RevokeInvite deletes an open invite.
func (s *Service) RevokeInvite(ctx context.Context, networkID, inviteID string) error {
	if err := s.store.deleteInvite(ctx, networkID, inviteID); err != nil {
		return err
	}
	s.offersChanged(networkID)
	return nil
}

// List returns every membership.
func (s *Service) List(ctx context.Context) ([]models.NetworkView, error) {
	rows, err := s.store.networks(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].JoinedAt.Before(rows[j].JoinedAt) })
	output := make([]models.NetworkView, 0, len(rows))
	for _, row := range rows {
		view, err := s.view(ctx, row)
		if err != nil {
			return nil, err
		}
		output = append(output, *view)
	}
	return output, nil
}

// Get returns one membership.
func (s *Service) Get(ctx context.Context, networkID string) (*models.NetworkView, error) {
	row, err := s.store.network(ctx, networkID)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			return nil, apierrors.NewNotFoundError("network", networkID)
		}
		return nil, err
	}
	return s.view(ctx, row)
}

func (s *Service) view(ctx context.Context, row record.Network) (*models.NetworkView, error) {
	view := &models.NetworkView{
		ID:            row.ID,
		Name:          row.Name,
		Slug:          row.Slug,
		ProviderID:    provider.NetworkProviderID(row.Slug),
		NodeID:        row.NodeID,
		NodeName:      row.NodeName,
		PublicAddress: row.PublicAddress,
		JoinedAt:      row.JoinedAt,
		Members:       []models.NetworkMember{},
		Shares:        []models.NetworkShare{},
		Invites:       []models.NetworkInviteView{},
	}
	rt := s.runtime(row.ID)
	if rt == nil {
		return view, nil
	}
	traffic, err := s.store.traffic(ctx, row.ID, time.Now().Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	served, sent := map[string]int64{}, map[string]int64{}
	for _, bucket := range traffic {
		served[bucket.NodeID] += bucket.Served
		sent[bucket.NodeID] += bucket.Sent
	}
	view.Members = rt.memberViews(served, sent)
	view.ModelCount = len(rt.mergedModels())
	rt.mutex.RLock()
	view.Reachable = rt.reachableLocked(rt.identity.NodeID)
	view.RemovedBy = rt.memberNameLocked(rt.removedBy)
	view.Name = rt.name
	rt.mutex.RUnlock()
	shares, err := s.shareViews(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	view.Shares = shares
	invites, err := s.store.invites(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, invite := range invites {
		if now.Before(invite.ExpiresAt) && invite.UsesLeft > 0 {
			view.Invites = append(view.Invites, models.NetworkInviteView{ID: invite.ID, UsesLeft: invite.UsesLeft, ExpiresAt: invite.ExpiresAt, CreatedAt: invite.CreatedAt})
		}
	}
	return view, nil
}

func (rt *runtime) memberName(nodeID string) string {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.memberNameLocked(nodeID)
}

func (rt *runtime) memberNameLocked(nodeID string) string {
	if nodeID == "" {
		return ""
	}
	if member, ok := rt.members[nodeID]; ok && member.Name != "" {
		return member.Name
	}
	return nodeID
}

// memberViews renders the members table. Removed members stay out.
func (rt *runtime) memberViews(served, sent map[string]int64) []models.NetworkMember {
	upstreams := rt.chooseUpstreams()
	type routeInfo struct {
		connection string
		relay      string
		roundTrip  time.Duration
	}
	routes := map[string]routeInfo{}
	for _, peerID := range rt.peerIDs() {
		connection, relay, roundTrip := rt.routeOf(peerID)
		routes[peerID] = routeInfo{connection: connection, relay: relay, roundTrip: roundTrip}
	}
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := []models.NetworkMember{}
	for nodeID, member := range rt.members {
		if member.Removed {
			continue
		}
		view := models.NetworkMember{
			NodeID:     nodeID,
			Name:       rt.memberNameLocked(nodeID),
			Local:      nodeID == rt.identity.NodeID,
			AdmittedBy: rt.memberNameLocked(member.AdmittedBy),
			Served:     served[nodeID],
			Sent:       sent[nodeID],
			Reachable:  rt.reachableLocked(nodeID),
		}
		if view.Local {
			view.Connection = "local"
			view.Address = rt.address
			view.Name = rt.nodeName
		} else {
			route := routes[nodeID]
			view.Connection = route.connection
			view.Relay = rt.memberNameLocked(route.relay)
			view.RoundTripMillis = route.roundTrip.Milliseconds()
		}
		if entry, ok := rt.states[nodeID]; ok {
			if !view.Local {
				view.Address = entry.state.Address
			}
			providers := map[string]bool{}
			for _, offer := range entry.state.Offers {
				providers[offer.ProviderID] = true
				view.FreeKeys += offer.Weight
				if chosen, ok := upstreams[offer.CatalogKey]; ok && chosen != offer.Upstream {
					view.Problem = "other_plugin:" + offer.CatalogKey
				}
			}
			view.Providers = len(providers)
			view.LastSeen = time.Unix(0, entry.state.Version).UTC()
		}
		if problem, ok := rt.problems[nodeID]; ok {
			view.Problem = problem
		}
		if member.Faulty {
			view.Problem = "conflicting_records"
		}
		output = append(output, view)
	}
	sort.Slice(output, func(i, j int) bool {
		if output[i].Local != output[j].Local {
			return output[i].Local
		}
		return output[i].Name < output[j].Name
	})
	return output
}

// defaultNodeName names this node when the operator gives no name.
func defaultNodeName() string {
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return "router"
}
