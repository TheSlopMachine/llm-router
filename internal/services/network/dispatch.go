package network

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
)

// Target is one place a pooled request runs: the local leg of this router,
// or one offer of a peer.
type Target struct {
	Local      bool
	NetworkID  string
	NodeID     string
	ShareID    string
	ProviderID string
	client     *http.Client
}

// Client returns an HTTP client whose every connection is a request stream
// to the target node. The local leg has none.
func (target Target) Client() *http.Client {
	return target.client
}

// Pin names the peer offer that holds state for a request, such as a video
// job. Later requests for that state run on the same offer.
type Pin struct {
	NetworkID string
	NodeID    string
	ShareID   string
}

// Pin returns the pin of a peer target.
func (target Target) Pin() Pin {
	return Pin{NetworkID: target.NetworkID, NodeID: target.NodeID, ShareID: target.ShareID}
}

// Next tells the pool what to do after a failed attempt.
type Next struct {
	// Continue tries the next candidate.
	Continue bool
	// Mute skips this candidate until the duration passes.
	Mute time.Duration
	// Stale skips this offer until its node publishes a new state.
	Stale bool
	// Path backs off every offer of the node: its link or relay failed.
	Path bool
}

// AttemptFunc runs one request on one target.
type AttemptFunc func(ctx context.Context, target Target) (Next, error)

// LocalLeg is this router's own capacity for a pooled request. Weight is
// the count of usable keys the request may use, 1 for keyless providers.
// Credentials are the ids of those keys.
type LocalLeg struct {
	Weight      int
	Credentials []string
}

type candidate struct {
	// runtime is nil for the local leg.
	runtime *runtime
	nodeID  string
	version int64
	offer   Offer
	// capacity is what the candidate has left for the requested model, nil
	// without a known limit.
	capacity *Capacity
	weight   float64
	score    float64
}

func offerKey(nodeID, shareID string) string {
	return nodeID + "/" + shareID
}

// Offered reports whether a peer offers a model of a provider: one that
// can run it now, or one that is muted or exhausted until a known time.
func (s *Service) Offered(providerID, modelName string) bool {
	for _, rt := range s.runtimeList() {
		usable, mutedUntil := rt.candidates(providerID, modelName)
		if len(usable) > 0 || !mutedUntil.IsZero() {
			return true
		}
	}
	return false
}

type stickyOfferTarget struct {
	local   bool
	nodeID  string
	shareID string
}

// orderStickyCandidates pins a continuing conversation to the node that served
// its previous turn so KV cache stays warm; new conversations without a session
// peer keep weighted load-balancing from s.rank.
func (s *Service) orderStickyCandidates(ctx context.Context, ranked []candidate) []candidate {
	if len(ranked) <= 1 {
		return ranked
	}
	session := dialogue.SessionFromContext(ctx)
	if session == nil {
		return ranked
	}
	nodeID, shareID := session.Peer()
	if nodeID == "" {
		return ranked
	}
	target := stickyOfferTarget{local: nodeID == "local", nodeID: nodeID, shareID: shareID}
	for i, chosen := range ranked {
		matchesLocal := target.local && chosen.runtime == nil
		matchesPeer := !target.local && chosen.runtime != nil && chosen.nodeID == target.nodeID && chosen.offer.ShareID == target.shareID
		if matchesLocal || matchesPeer {
			if i == 0 {
				return ranked
			}
			reordered := make([]candidate, 0, len(ranked))
			reordered = append(reordered, ranked[i])
			reordered = append(reordered, ranked[:i]...)
			reordered = append(reordered, ranked[i+1:]...)
			return reordered
		}
	}
	return ranked
}

func (s *Service) rememberStickyTarget(ctx context.Context, chosen candidate) {
	session := dialogue.SessionFromContext(ctx)
	if session == nil {
		return
	}
	if chosen.runtime == nil {
		session.SetPeer("local", "")
		return
	}
	session.SetPeer(chosen.nodeID, chosen.offer.ShareID)
}

// Run runs a request on the pool of a provider model: the local leg, when
// given, and the offers of every network this router is in. Each candidate
// runs at most once, preferring the session's previous node before falling
// back to rank order, until one succeeds or an attempt says to stop.
func (s *Service) Run(ctx context.Context, providerID, modelName string, local *LocalLeg, attempt AttemptFunc) error {
	pool := []candidate{}
	soonest := time.Time{}
	for _, rt := range s.runtimeList() {
		usable, mutedUntil := rt.candidates(providerID, modelName)
		pool = append(pool, usable...)
		if !mutedUntil.IsZero() && (soonest.IsZero() || mutedUntil.Before(soonest)) {
			soonest = mutedUntil
		}
	}
	if local != nil && local.Weight > 0 {
		capacities, err := s.capacity(ctx, providerID, local.Credentials, []string{modelName})
		if err != nil {
			return err
		}
		capacity := capacityOf(capacities, modelName)
		// Without a usable peer the local leg runs anyway: its own failure
		// says more than a pool answer.
		if len(pool) == 0 || (!s.localMuted(providerID) && capacity.exhaustedUntil(time.Now()).IsZero()) {
			pool = append(pool, candidate{offer: Offer{ProviderID: providerID, Weight: local.Weight}, capacity: capacity})
		}
	}
	ranked := s.orderStickyCandidates(ctx, s.rank(pool))
	if len(ranked) == 0 {
		if !soonest.IsZero() {
			seconds := max(1, int(time.Until(soonest).Round(time.Second)/time.Second))
			return &models.ProviderError{StatusCode: http.StatusTooManyRequests, Code: apierrors.CodeRateLimit, Message: fmt.Sprintf("Every node that offers %s/%s is at its rate limit.", providerID, modelName), Headers: map[string]string{"Retry-After": strconv.Itoa(seconds)}}
		}
		return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeModelUnavailable, Message: fmt.Sprintf("No node offers %s/%s.", providerID, modelName)}
	}
	var lastErr error
	for _, chosen := range ranked {
		if err := ctx.Err(); err != nil {
			return err
		}
		var next Next
		var err error
		if chosen.runtime == nil {
			next, err = s.tryLocal(ctx, providerID, attempt)
		} else {
			next, err = chosen.runtime.try(ctx, chosen, attempt)
		}
		if err == nil {
			s.rememberStickyTarget(ctx, chosen)
			return nil
		}
		lastErr = err
		if !next.Continue {
			return err
		}
	}
	return lastErr
}

// RunOn runs a request on one pinned offer.
func (s *Service) RunOn(ctx context.Context, pin Pin, attempt AttemptFunc) error {
	rt := s.runtime(pin.NetworkID)
	if rt == nil {
		return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "This router is no longer in the network that holds this job."}
	}
	state, ok := rt.stateOf(pin.NodeID)
	if !ok {
		return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "The node that holds this job is not known."}
	}
	for _, offer := range state.Offers {
		if offer.ShareID == pin.ShareID {
			_, err := rt.try(ctx, candidate{runtime: rt, nodeID: pin.NodeID, version: state.Version, offer: offer}, attempt)
			return err
		}
	}
	return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "The node that holds this job no longer shares the provider."}
}

func (s *Service) runtimeList() []*runtime {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	output := make([]*runtime, 0, len(s.runtimes))
	for _, rt := range s.runtimes {
		output = append(output, rt)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].id < output[j].id })
	return output
}

func (s *Service) localMuted(providerID string) bool {
	s.balanceMutex.Lock()
	defer s.balanceMutex.Unlock()
	return time.Now().Before(s.localMutes[providerID])
}

// tryLocal runs the local leg and records its outcome for later ranking.
func (s *Service) tryLocal(ctx context.Context, providerID string, attempt AttemptFunc) (Next, error) {
	s.balanceMutex.Lock()
	s.localOpen[providerID]++
	s.balanceMutex.Unlock()
	next, err := attempt(ctx, Target{Local: true, ProviderID: providerID})
	s.balanceMutex.Lock()
	defer s.balanceMutex.Unlock()
	s.localOpen[providerID]--
	if s.localOpen[providerID] <= 0 {
		delete(s.localOpen, providerID)
	}
	if err == nil {
		delete(s.localMutes, providerID)
		return next, nil
	}
	if next.Mute > 0 {
		s.localMutes[providerID] = time.Now().Add(next.Mute)
	}
	return next, err
}

// try runs one attempt on a peer offer and records its outcome.
func (rt *runtime) try(ctx context.Context, chosen candidate, attempt AttemptFunc) (Next, error) {
	key := offerKey(chosen.nodeID, chosen.offer.ShareID)
	rt.mutex.Lock()
	rt.open[key]++
	rt.mutex.Unlock()
	defer func() {
		rt.mutex.Lock()
		rt.open[key]--
		if rt.open[key] <= 0 {
			delete(rt.open, key)
		}
		rt.mutex.Unlock()
	}()
	target := Target{NetworkID: rt.id, NodeID: chosen.nodeID, ShareID: chosen.offer.ShareID, ProviderID: chosen.offer.ProviderID, client: rt.clientFor(chosen.nodeID)}
	next, err := attempt(ctx, target)
	rt.mutex.Lock()
	defer rt.mutex.Unlock()
	if err == nil {
		delete(rt.pathMutes, chosen.nodeID)
		delete(rt.pathDelay, chosen.nodeID)
		return next, nil
	}
	if next.Mute > 0 {
		// Offers come and go with peer shares: drop the mutes that ended so
		// keys of past offers do not stay.
		now := time.Now()
		for mutedKey, until := range rt.mutes {
			if !now.Before(until) {
				delete(rt.mutes, mutedKey)
			}
		}
		rt.mutes[key] = now.Add(next.Mute)
	}
	if next.Stale {
		rt.stale[chosen.nodeID] = chosen.version
	}
	if next.Path {
		delay := min(max(time.Second, rt.pathDelay[chosen.nodeID]*2), 30*time.Second)
		rt.pathDelay[chosen.nodeID] = delay
		rt.pathMutes[chosen.nodeID] = time.Now().Add(delay)
	}
	rt.service.logger.Debug("Network attempt fails", "network_id", rt.id, "peer_node_id", chosen.nodeID, "offer_provider_id", chosen.offer.ProviderID, "error", err)
	return next, err
}

// clientFor returns an HTTP client that reaches a peer node.
func (rt *runtime) clientFor(nodeID string) *http.Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return rt.openStream(ctx, nodeID, streamRequest)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
}

// peerStates copies the states of current members other than this node.
func (rt *runtime) peerStates() map[string]NodeState {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := make(map[string]NodeState, len(rt.states))
	for nodeID, entry := range rt.states {
		if nodeID == rt.identity.NodeID {
			continue
		}
		if member, ok := rt.members[nodeID]; !ok || member.Removed {
			continue
		}
		output[nodeID] = entry.state
	}
	return output
}

// candidates lists the usable peer offers of a model in this network after
// the upstream identity check, and the soonest time one of the muted or
// exhausted others serves again (zero when there is none).
func (rt *runtime) candidates(providerID, modelName string) ([]candidate, time.Time) {
	states := rt.peerStates()
	chosenUpstream := rt.chooseUpstreams(states)[providerID]
	now := time.Now()
	output := []candidate{}
	soonest := time.Time{}
	for nodeID, state := range states {
		if route, _, _ := rt.routeOf(nodeID); route == "offline" {
			continue
		}
		rt.mutex.RLock()
		pathMuted := now.Before(rt.pathMutes[nodeID])
		staleVersion, stale := rt.stale[nodeID]
		rt.mutex.RUnlock()
		if pathMuted || (stale && staleVersion >= state.Version) {
			continue
		}
		for _, offer := range state.Offers {
			if offer.ProviderID != providerID || offer.Upstream != chosenUpstream || offer.Weight <= 0 || !containsString(offer.Models, modelName) {
				continue
			}
			rt.mutex.RLock()
			mutedUntil := rt.mutes[offerKey(nodeID, offer.ShareID)]
			rt.mutex.RUnlock()
			capacity := capacityOf(offer.Capacity, modelName)
			if until := capacity.exhaustedUntil(now); until.After(mutedUntil) {
				mutedUntil = until
			}
			if now.Before(mutedUntil) {
				if soonest.IsZero() || mutedUntil.Before(soonest) {
					soonest = mutedUntil
				}
				continue
			}
			output = append(output, candidate{runtime: rt, nodeID: nodeID, version: state.Version, offer: offer, capacity: capacity})
		}
	}
	return output, soonest
}

// chooseUpstreams picks one upstream identity per provider id: the one this
// router serves itself, else the one most nodes offer, then the lower
// identity.
func (rt *runtime) chooseUpstreams(states map[string]NodeState) map[string]string {
	counts := map[string]map[string]int{}
	for _, state := range states {
		seen := map[string]bool{}
		for _, offer := range state.Offers {
			if seen[offer.ProviderID+"\x00"+offer.Upstream] {
				continue
			}
			seen[offer.ProviderID+"\x00"+offer.Upstream] = true
			if counts[offer.ProviderID] == nil {
				counts[offer.ProviderID] = map[string]int{}
			}
			counts[offer.ProviderID][offer.Upstream]++
		}
	}
	output := make(map[string]string, len(counts))
	for providerID, upstreams := range counts {
		if installed, ok := rt.service.installedUpstream(providerID); ok {
			output[providerID] = installed
			continue
		}
		best, bestCount := "", -1
		for upstream, count := range upstreams {
			if count > bestCount || (count == bestCount && upstream < best) {
				best, bestCount = upstream, count
			}
		}
		output[providerID] = best
	}
	return output
}

// installedUpstream returns the upstream identity of the local provider row
// with this id, if this router serves it itself.
func (s *Service) installedUpstream(providerID string) (string, bool) {
	instance, err := s.providers.Get(s.ctx, providerID)
	if err != nil {
		return "", false
	}
	return s.upstreamOf(instance)
}

// rank orders candidates. A candidate weighs its keys times what they have
// left, and load per weight is the score. Two
// candidates drawn at random by weight lead, the lower score first; the
// rest follow by score. Random draws keep many origins from all picking the
// same idle offer while gossiped load is still a little old.
func (s *Service) rank(candidates []candidate) []candidate {
	if len(candidates) == 0 {
		return candidates
	}
	now := time.Now()
	for i := range candidates {
		candidates[i].weight = float64(candidates[i].offer.Weight) * candidates[i].capacity.share(now)
		candidates[i].score = float64(s.estimateOpen(candidates[i])+1) / candidates[i].weight
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].score < candidates[j].score })
	if len(candidates) < 2 {
		return candidates
	}
	first := weightedPick(candidates, -1)
	second := weightedPick(candidates, first)
	if candidates[second].score < candidates[first].score {
		first, second = second, first
	}
	output := []candidate{candidates[first], candidates[second]}
	for i := range candidates {
		if i != first && i != second {
			output = append(output, candidates[i])
		}
	}
	return output
}

// estimateOpen is the load of a candidate. The local leg counts exactly:
// this router's own requests plus the ones it runs for peers on the same
// keys. A peer offer takes the larger of the gossiped count and this
// router's own open requests on it.
func (s *Service) estimateOpen(chosen candidate) int {
	if chosen.runtime == nil {
		return s.localLoad(chosen.offer.ProviderID) + s.sharedLoad(chosen.offer.ProviderID)
	}
	chosen.runtime.mutex.RLock()
	defer chosen.runtime.mutex.RUnlock()
	return max(chosen.offer.InFlight, chosen.runtime.open[offerKey(chosen.nodeID, chosen.offer.ShareID)])
}

// localLoad counts the requests this router's clients run on its own keys
// of a provider.
func (s *Service) localLoad(providerID string) int {
	s.balanceMutex.Lock()
	defer s.balanceMutex.Unlock()
	return s.localOpen[providerID]
}

// sharedLoad counts the requests this router runs for peers on its own
// keys of a provider, across every network.
func (s *Service) sharedLoad(providerID string) int {
	total := 0
	for _, rt := range s.runtimeList() {
		state, ok := rt.stateOf(rt.identity.NodeID)
		if !ok {
			continue
		}
		rt.mutex.RLock()
		for _, offer := range state.Offers {
			if offer.ProviderID == providerID {
				total += rt.inFlight[offer.ShareID]
			}
		}
		rt.mutex.RUnlock()
	}
	return total
}

// weightedPick draws one index by weight, skipping one index.
func weightedPick(candidates []candidate, skip int) int {
	total := 0.0
	for i, current := range candidates {
		if i != skip {
			total += current.weight
		}
	}
	draw := rand.Float64() * total
	last := 0
	for i, current := range candidates {
		if i == skip {
			continue
		}
		if draw < current.weight {
			return i
		}
		draw -= current.weight
		last = i
	}
	return last
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// PeerModels returns the models peers offer under a provider id across
// every network, each with the number of nodes that offer it. Offline
// nodes count: their offers come back with them.
func (s *Service) PeerModels(providerID string) []modelinfo.PeerModel {
	merged := map[string]modelinfo.PeerModel{}
	for _, rt := range s.runtimeList() {
		states := rt.peerStates()
		chosen := rt.chooseUpstreams(states)[providerID]
		nodeIDs := make([]string, 0, len(states))
		for nodeID := range states {
			nodeIDs = append(nodeIDs, nodeID)
		}
		sort.Strings(nodeIDs)
		for _, nodeID := range nodeIDs {
			state := states[nodeID]
			rt.mutex.RLock()
			catalog, ok := rt.catalogs[state.CatalogDigest]
			rt.mutex.RUnlock()
			if !ok {
				continue
			}
			seen := map[string]bool{}
			for _, offer := range state.Offers {
				if offer.ProviderID != providerID || offer.Upstream != chosen {
					continue
				}
				for _, info := range catalog.Shares[offer.ShareID] {
					if seen[info.Name] {
						continue
					}
					seen[info.Name] = true
					entry, exists := merged[info.Name]
					if !exists {
						entry = modelinfo.PeerModel{ModelInfo: info}
					}
					entry.Nodes++
					merged[info.Name] = entry
				}
			}
		}
	}
	output := make([]modelinfo.PeerModel, 0, len(merged))
	for _, entry := range merged {
		output = append(output, entry)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Name < output[j].Name })
	return output
}

// OfferedProviders returns every provider id a peer offers, held states of
// offline nodes included, with the provider name the lowest node id gives.
func (s *Service) OfferedProviders() map[string]string {
	output := map[string]string{}
	for _, rt := range s.runtimeList() {
		states := rt.peerStates()
		upstreams := rt.chooseUpstreams(states)
		nodeIDs := make([]string, 0, len(states))
		for nodeID := range states {
			nodeIDs = append(nodeIDs, nodeID)
		}
		sort.Strings(nodeIDs)
		for _, nodeID := range nodeIDs {
			for _, offer := range states[nodeID].Offers {
				if offer.Upstream != upstreams[offer.ProviderID] {
					continue
				}
				if output[offer.ProviderID] == "" {
					output[offer.ProviderID] = offer.ProviderName
				}
			}
		}
	}
	return output
}

// OffersProvider reports whether a peer offers a provider id, held states
// of offline nodes included.
func (s *Service) OffersProvider(providerID string) bool {
	_, ok := s.OfferedProviders()[providerID]
	return ok
}

// NodesOffering counts the peer nodes that offer a provider id across
// every network.
func (s *Service) NodesOffering(providerID string) int {
	count := 0
	for _, rt := range s.runtimeList() {
		states := rt.peerStates()
		chosen := rt.chooseUpstreams(states)[providerID]
		for _, state := range states {
			for _, offer := range state.Offers {
				if offer.ProviderID == providerID && offer.Upstream == chosen {
					count++
					break
				}
			}
		}
	}
	return count
}
