package network

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
)

// stateEntry is the latest verified state of one node.
type stateEntry struct {
	state       NodeState
	signed      SignedState
	persistedAt time.Time
	persisted   string
}

// runtime is the live side of one membership: roster, node states,
// catalogs, links, offers and balancing state. Its mutex guards every map;
// network calls never run while it is held.
type runtime struct {
	service  *Service
	id       string
	identity Identity

	mutex          sync.RWMutex
	name           string
	nodeName       string
	address        string
	roster         *Roster
	members        map[string]*Member
	removedBy      string
	states         map[string]*stateEntry
	catalogs       map[string]Catalog
	fetching       map[string]bool
	links          map[string]*link
	inboundDialers map[string]time.Time
	problems       map[string]string
	nextDial       map[string]time.Time
	dialDelay      map[string]time.Duration
	dialing        map[string]bool
	localInvites   []OpenInvite
	inFlight       map[string]int
	open           map[string]int
	mutes          map[string]time.Time
	stale          map[string]int64
	pathMutes      map[string]time.Time
	pathDelay      map[string]time.Duration
	shareServed    map[string]int64

	changed     chan struct{}
	offersDirty chan struct{}
	dialNow     chan struct{}
	// publishMutex serializes synchronous and offerLoop local state publications
	// so older reads never overwrite newer state. Always acquire publishMutex
	// before mutex, never reverse.
	publishMutex sync.Mutex
	peerListener *streamListener
	peerServer   *http.Server
	ctx          context.Context
	cancel       context.CancelFunc
	group        sync.WaitGroup
}

func newRuntime(service *Service, row record.Network, identity Identity, records []SignedRecord, states []SignedState) (*runtime, error) {
	roster := newRoster(row.ID)
	for _, signed := range records {
		if _, err := roster.add(signed); err != nil {
			return nil, fmt.Errorf("load roster record: %w", err)
		}
	}
	members, err := roster.members()
	if err != nil {
		return nil, fmt.Errorf("derive members: %w", err)
	}
	ctx, cancel := context.WithCancel(service.ctx)
	rt := &runtime{
		service:        service,
		id:             row.ID,
		identity:       identity,
		name:           row.Name,
		nodeName:       row.NodeName,
		address:        row.PublicAddress,
		roster:         roster,
		members:        members,
		states:         map[string]*stateEntry{},
		catalogs:       map[string]Catalog{},
		fetching:       map[string]bool{},
		links:          map[string]*link{},
		inboundDialers: map[string]time.Time{},
		problems:       map[string]string{},
		nextDial:       map[string]time.Time{},
		dialDelay:      map[string]time.Duration{},
		dialing:        map[string]bool{},
		inFlight:       map[string]int{},
		open:           map[string]int{},
		mutes:          map[string]time.Time{},
		stale:          map[string]int64{},
		pathMutes:      map[string]time.Time{},
		pathDelay:      map[string]time.Duration{},
		shareServed:    map[string]int64{},
		changed:        make(chan struct{}, 1),
		offersDirty:    make(chan struct{}, 1),
		dialNow:        make(chan struct{}, 1),
		ctx:            ctx,
		cancel:         cancel,
	}
	if member, ok := members[identity.NodeID]; ok && member.Removed {
		rt.removedBy = member.RemovedBy
	}
	for _, signed := range states {
		rt.applyState(signed, "")
	}
	rt.peerListener = newStreamListener()
	rt.peerServer = &http.Server{
		Handler:           http.HandlerFunc(rt.servePeerHTTP),
		ReadHeaderTimeout: handshakeTimeout,
		ConnContext:       peerConnContext,
	}
	return rt, nil
}

// start runs the background loops of the runtime.
func (rt *runtime) start() {
	rt.spawn(func() {
		if err := rt.peerServer.Serve(rt.peerListener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, errListenerClosed) {
			rt.service.logger.Warn("Peer server fails", "network_id", rt.id, "error", err)
		}
	})
	rt.spawn(rt.offerLoop)
	rt.spawn(rt.dialLoop)
	rt.spawn(rt.syncLoop)
}

func (rt *runtime) spawn(function func()) {
	rt.group.Add(1)
	go func() {
		defer rt.group.Done()
		function()
	}()
}

// stop closes every link and waits for the loops.
func (rt *runtime) stop() {
	rt.cancel()
	rt.mutex.Lock()
	links := make([]*link, 0, len(rt.links))
	for _, current := range rt.links {
		links = append(links, current)
	}
	rt.mutex.Unlock()
	for _, current := range links {
		current.close()
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.peerServer.Shutdown(shutdownContext); err != nil {
		rt.service.logger.Debug("Peer server shutdown fails", "network_id", rt.id, "error", err)
	}
	rt.peerListener.Close()
	rt.group.Wait()
}

// notifyChanged asks the sync loop to run soon.
func (rt *runtime) notifyChanged() {
	select {
	case rt.changed <- struct{}{}:
	default:
	}
}

// markOffersDirty asks the offer loop to rebuild now.
func (rt *runtime) markOffersDirty() {
	select {
	case rt.offersDirty <- struct{}{}:
	default:
	}
}

// notifyDial asks the dial loop to check due targets now.
func (rt *runtime) notifyDial() {
	select {
	case rt.dialNow <- struct{}{}:
	default:
	}
}

// isRemoved reports whether the roster removed this node.
func (rt *runtime) isRemoved() bool {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.removedBy != ""
}

// memberKey returns the key of a current member.
func (rt *runtime) memberKey(nodeID string) (ed25519.PublicKey, bool) {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.memberKeyLocked(nodeID)
}

func (rt *runtime) memberKeyLocked(nodeID string) (ed25519.PublicKey, bool) {
	member, ok := rt.members[nodeID]
	if !ok || member.Removed {
		return nil, false
	}
	return member.PublicKey, true
}

// verifyMember accepts a TLS peer key that belongs to a current member.
func (rt *runtime) verifyMember(public ed25519.PublicKey) error {
	key, ok := rt.memberKey(NodeIDFor(public))
	if !ok || !key.Equal(public) {
		return errors.New("peer is not a member of the network")
	}
	return nil
}

// verifyNode accepts only the key of one node.
func verifyNode(nodeID string) func(ed25519.PublicKey) error {
	return func(public ed25519.PublicKey) error {
		if NodeIDFor(public) != nodeID {
			return fmt.Errorf("peer key belongs to node %s, want %s", NodeIDFor(public), nodeID)
		}
		return nil
	}
}

// applyRecords merges roster records from a peer and persists the ones
// that changed the roster. It reports whether anything changed.
func (rt *runtime) applyRecords(records []SignedRecord) bool {
	if len(records) == 0 {
		return false
	}
	rt.mutex.Lock()
	changed := []SignedRecord{}
	for _, signed := range records {
		added, err := rt.roster.add(signed)
		if err != nil {
			rt.service.logger.Warn("Roster record rejects", "network_id", rt.id, "error", err)
			continue
		}
		if added {
			changed = append(changed, signed)
		}
	}
	if len(changed) == 0 {
		rt.mutex.Unlock()
		return false
	}
	members, err := rt.roster.members()
	if err != nil {
		rt.mutex.Unlock()
		rt.service.logger.Warn("Roster derivation fails", "network_id", rt.id, "error", err)
		return false
	}
	rt.members = members
	removedPeers := []*link{}
	forgotten := []string{}
	for nodeID, member := range members {
		if !member.Removed {
			continue
		}
		if nodeID == rt.identity.NodeID {
			if rt.removedBy == "" {
				rt.removedBy = member.RemovedBy
				rt.service.logger.Info("Node is removed from network", "network_id", rt.id, "peer_node_id", member.RemovedBy)
			}
			for _, current := range rt.links {
				removedPeers = append(removedPeers, current)
			}
			continue
		}
		if current, ok := rt.links[nodeID]; ok {
			removedPeers = append(removedPeers, current)
		}
		if _, ok := rt.states[nodeID]; ok {
			delete(rt.states, nodeID)
			forgotten = append(forgotten, nodeID)
		}
		delete(rt.pathDelay, nodeID)
		delete(rt.pathMutes, nodeID)
		delete(rt.stale, nodeID)
		delete(rt.problems, nodeID)
		delete(rt.dialDelay, nodeID)
	}
	rt.dropUnusedCatalogsLocked()
	rt.mutex.Unlock()
	if err := rt.service.store.putRecords(rt.ctx, rt.id, changed); err != nil {
		rt.service.logger.Warn("Roster record store fails", "network_id", rt.id, "error", err)
	}
	for _, nodeID := range forgotten {
		if err := rt.service.store.deleteState(rt.ctx, rt.id, nodeID); err != nil {
			rt.service.logger.Debug("Node state delete fails", "network_id", rt.id, "peer_node_id", nodeID, "error", err)
		}
	}
	// A removal travels over one last sync before the link to the removed
	// node closes: the removed node learns it, and a node that left tells its
	// peers. No new link to a removed node opens afterwards.
	for _, current := range removedPeers {
		rt.spawn(func() {
			pushContext, cancel := context.WithTimeout(rt.ctx, handshakeTimeout)
			defer cancel()
			if err := rt.syncWith(pushContext, current.peerID); err != nil {
				rt.service.logger.Debug("Membership sync fails", "network_id", rt.id, "peer_node_id", current.peerID, "error", err)
			}
			current.close()
		})
	}
	rt.notifyDial()
	rt.notifyChanged()
	return true
}

// dropUnusedCatalogsLocked keeps only the catalogs a held node state names.
// A node publishes a new digest whenever its shares or models change, so
// past catalogs would otherwise stay for the life of the process. The caller
// holds mutex for writing.
func (rt *runtime) dropUnusedCatalogsLocked() {
	named := make(map[string]bool, len(rt.states))
	for _, entry := range rt.states {
		named[entry.state.CatalogDigest] = true
	}
	for digest := range rt.catalogs {
		if !named[digest] {
			delete(rt.catalogs, digest)
		}
	}
}

// applyState verifies and stores a node state. from names the neighbor that
// sent it; an empty from means the state came from storage.
func (rt *runtime) applyState(signed SignedState, from string) bool {
	state, err := verifyState(signed, rt.id, func(nodeID string) (ed25519.PublicKey, bool) {
		return rt.memberKeyLockedFree(nodeID)
	})
	if err != nil {
		if from != "" {
			rt.service.logger.Debug("Node state rejects", "network_id", rt.id, "peer_node_id", from, "error", err)
		}
		return false
	}
	if state.NodeID == rt.identity.NodeID && from != "" {
		return false
	}
	rt.mutex.Lock()
	existing := rt.states[state.NodeID]
	if existing != nil && existing.state.Version >= state.Version {
		rt.mutex.Unlock()
		return false
	}
	entry := &stateEntry{state: state, signed: signed}
	if existing != nil {
		entry.persistedAt, entry.persisted = existing.persistedAt, existing.persisted
	}
	if from == "" {
		entry.persistedAt, entry.persisted = time.Now(), state.Address
	}
	addressChanged := state.NodeID != rt.identity.NodeID && state.Address != "" && (existing == nil || existing.state.Address != state.Address)
	if addressChanged {
		delete(rt.dialDelay, state.NodeID)
		delete(rt.nextDial, state.NodeID)
	}
	rt.states[state.NodeID] = entry
	rt.dropUnusedCatalogsLocked()
	delete(rt.stale, state.NodeID)
	persist := from != "" && (entry.persisted != state.Address || time.Since(entry.persistedAt) > time.Minute)
	if persist {
		entry.persistedAt, entry.persisted = time.Now(), state.Address
	}
	_, haveCatalog := rt.catalogs[state.CatalogDigest]
	fetch := from != "" && state.CatalogDigest != "" && !haveCatalog && !rt.fetching[state.CatalogDigest]
	if fetch {
		rt.fetching[state.CatalogDigest] = true
	}
	rt.mutex.Unlock()
	if persist {
		if err := rt.service.store.putState(rt.ctx, rt.id, state.NodeID, signed); err != nil {
			rt.service.logger.Debug("Node state store fails", "network_id", rt.id, "peer_node_id", state.NodeID, "error", err)
		}
	}
	if fetch {
		rt.spawn(func() { rt.fetchCatalog(from, state.NodeID, state.CatalogDigest) })
	}
	if from != "" {
		if addressChanged {
			rt.notifyDial()
		}
		rt.notifyChanged()
		rt.service.offersMoved()
	}
	return true
}

// memberKeyLockedFree reads a member key while the caller holds no lock.
func (rt *runtime) memberKeyLockedFree(nodeID string) (ed25519.PublicKey, bool) {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.memberKeyLocked(nodeID)
}

// signedStates returns every stored state, the local one included.
func (rt *runtime) signedStates() []SignedState {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := make([]SignedState, 0, len(rt.states))
	for _, entry := range rt.states {
		output = append(output, entry.signed)
	}
	return output
}

// stateVersions returns the state version held per node.
func (rt *runtime) stateVersions() map[string]int64 {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := make(map[string]int64, len(rt.states))
	for nodeID, entry := range rt.states {
		output[nodeID] = entry.state.Version
	}
	return output
}

// newerStates returns the states a peer with the given versions lacks.
func (rt *runtime) newerStates(versions map[string]int64) []SignedState {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := []SignedState{}
	for nodeID, entry := range rt.states {
		if entry.state.Version > versions[nodeID] {
			output = append(output, entry.signed)
		}
	}
	return output
}

// nextSequence returns the next sequence for a record this node signs.
func (rt *runtime) nextSequenceLocked(stored int64) int64 {
	return max(stored, rt.roster.highestSequence(rt.identity.NodeID)) + 1
}

// signOwnRecord signs, stores and applies one record of this node.
func (rt *runtime) signOwnRecord(ctx context.Context, build func(sequence int64) RosterRecord) (SignedRecord, error) {
	row, err := rt.service.store.network(ctx, rt.id)
	if err != nil {
		return SignedRecord{}, err
	}
	rt.mutex.Lock()
	sequence := rt.nextSequenceLocked(row.Sequence)
	rt.mutex.Unlock()
	record := build(sequence)
	record.NetworkID = rt.id
	record.SignerNodeID = rt.identity.NodeID
	record.SignerSequence = sequence
	record.CreatedAt = time.Now().UTC()
	signed, err := signRecord(rt.identity, record)
	if err != nil {
		return SignedRecord{}, err
	}
	if err := rt.service.store.putOwnRecord(ctx, rt.id, signed, sequence); err != nil {
		return SignedRecord{}, err
	}
	rt.applyRecords([]SignedRecord{signed})
	return signed, nil
}

// memberIDs returns current members other than this node, sorted.
func (rt *runtime) peerIDs() []string {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := []string{}
	for nodeID, member := range rt.members {
		if nodeID != rt.identity.NodeID && !member.Removed {
			output = append(output, nodeID)
		}
	}
	sort.Strings(output)
	return output
}

// stateOf returns the latest state of a node.
func (rt *runtime) stateOf(nodeID string) (NodeState, bool) {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	entry, ok := rt.states[nodeID]
	if !ok {
		return NodeState{}, false
	}
	return entry.state, true
}

// reachableLocked reports whether a node has an address that peers dialed.
func (rt *runtime) reachableLocked(nodeID string) bool {
	if nodeID == rt.identity.NodeID {
		return rt.address != "" && rt.recentDialersLocked() > 0
	}
	entry, ok := rt.states[nodeID]
	return ok && entry.state.Address != "" && len(entry.state.InboundDialers) > 0
}

func (rt *runtime) recentDialersLocked() int {
	now := time.Now()
	count := 0
	for nodeID, at := range rt.inboundDialers {
		if now.Sub(at) < dialerMemory {
			count++
		} else {
			delete(rt.inboundDialers, nodeID)
		}
	}
	return count
}

// equalJSON compares two values by their encoding.
func equalJSON(first, second any) bool {
	firstBody, firstErr := json.Marshal(first)
	secondBody, secondErr := json.Marshal(second)
	return firstErr == nil && secondErr == nil && string(firstBody) == string(secondBody)
}
