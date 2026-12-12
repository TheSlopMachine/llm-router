package network

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// Target is one place a network request can run.
type Target struct {
	NodeID     string
	ShareID    string
	ProviderID string
	Local      bool
	client     *http.Client
}

// Client returns an HTTP client whose every connection is a request stream
// to the target node. The local node is reached through an in-memory pipe
// and the same peer server, so it runs requests exactly as a peer would.
func (target Target) Client() *http.Client {
	return target.client
}

// Next tells the dispatcher what to do after a failed attempt.
type Next struct {
	// Continue tries the next offer.
	Continue bool
	// Mute skips this offer until the duration passes.
	Mute time.Duration
	// Stale skips this offer until its node publishes a new state.
	Stale bool
	// Path backs off every offer of the node: its link or relay failed.
	Path bool
}

// AttemptFunc runs one request on one target.
type AttemptFunc func(ctx context.Context, target Target) (Next, error)

type candidate struct {
	nodeID  string
	version int64
	offer   Offer
	score   float64
}

func offerKey(nodeID, shareID string) string {
	return nodeID + "/" + shareID
}

// errNetworkNotRunning answers requests for a network whose runtime is not
// up: during startup, or after the node left.
func errNetworkNotRunning(providerID string) error {
	return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeModelUnavailable, Message: fmt.Sprintf("The network of %s is not running.", providerID)}
}

// Dispatch runs a request of a network model on the ranked offers, each at
// most once, until one succeeds or the attempt says to stop.
func (s *Service) Dispatch(ctx context.Context, providerID, catalogKey, modelName string, attempt AttemptFunc) error {
	rt := s.runtimeByProvider(providerID)
	if rt == nil {
		return errNetworkNotRunning(providerID)
	}
	ranked := rt.rank(rt.candidates(catalogKey, modelName))
	if len(ranked) == 0 {
		return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeModelUnavailable, Message: fmt.Sprintf("No node offers %s/%s.", catalogKey, modelName)}
	}
	var lastErr error
	for _, chosen := range ranked {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := rt.try(ctx, chosen, attempt)
		if err == nil {
			return nil
		}
		lastErr = err
		if !next.Continue {
			return err
		}
	}
	return lastErr
}

// DispatchTo runs a request on one pinned offer, such as the node that
// holds a video job.
func (s *Service) DispatchTo(ctx context.Context, providerID, nodeID, shareID string, attempt AttemptFunc) error {
	rt := s.runtimeByProvider(providerID)
	if rt == nil {
		return errNetworkNotRunning(providerID)
	}
	state, ok := rt.stateOf(nodeID)
	if !ok {
		return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "The node that holds this job is not known."}
	}
	for _, offer := range state.Offers {
		if offer.ShareID == shareID {
			_, err := rt.try(ctx, candidate{nodeID: nodeID, version: state.Version, offer: offer}, attempt)
			return err
		}
	}
	return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: "node_unavailable", Message: "The node that holds this job no longer shares the provider."}
}

// try runs one attempt and records its outcome for later ranking.
func (rt *runtime) try(ctx context.Context, chosen candidate, attempt AttemptFunc) (Next, error) {
	local := chosen.nodeID == rt.identity.NodeID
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
	target := Target{NodeID: chosen.nodeID, ShareID: chosen.offer.ShareID, ProviderID: chosen.offer.ProviderID, Local: local, client: rt.clientFor(chosen.nodeID)}
	next, err := attempt(ctx, target)
	rt.countTraffic(chosen.nodeID, false, true, err != nil)
	rt.mutex.Lock()
	defer rt.mutex.Unlock()
	if err == nil {
		delete(rt.pathMutes, chosen.nodeID)
		rt.pathDelay[chosen.nodeID] = 0
		return next, nil
	}
	if next.Mute > 0 {
		rt.mutes[key] = time.Now().Add(next.Mute)
	}
	if next.Stale {
		rt.stale[chosen.nodeID] = chosen.version
	}
	if next.Path && !local {
		delay := min(max(time.Second, rt.pathDelay[chosen.nodeID]*2), 30*time.Second)
		rt.pathDelay[chosen.nodeID] = delay
		rt.pathMutes[chosen.nodeID] = time.Now().Add(delay)
	}
	rt.service.logger.Debug("Network attempt fails", "network_id", rt.id, "node_id", chosen.nodeID, "offer_provider_id", chosen.offer.ProviderID, "error", err)
	return next, err
}

// clientFor returns an HTTP client that reaches a node.
func (rt *runtime) clientFor(nodeID string) *http.Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		if nodeID == rt.identity.NodeID {
			originSide, peerSide := net.Pipe()
			if err := rt.peerListener.push(&peerConn{Conn: peerSide, peerID: nodeID}); err != nil {
				originSide.Close()
				return nil, err
			}
			return originSide, nil
		}
		return rt.openStream(ctx, nodeID, streamRequest)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
}

// candidates lists the usable offers of a model across every node, this
// one included, after the upstream identity check.
func (rt *runtime) candidates(catalogKey, modelName string) []candidate {
	type stateCopy struct {
		nodeID string
		state  NodeState
	}
	rt.mutex.RLock()
	states := make([]stateCopy, 0, len(rt.states))
	for nodeID, entry := range rt.states {
		if member, ok := rt.members[nodeID]; !ok || member.Removed {
			continue
		}
		states = append(states, stateCopy{nodeID: nodeID, state: entry.state})
	}
	rt.mutex.RUnlock()
	chosenUpstream := rt.chooseUpstreams()[catalogKey]
	now := time.Now()
	output := []candidate{}
	for _, entry := range states {
		if entry.nodeID != rt.identity.NodeID {
			if route, _, _ := rt.routeOf(entry.nodeID); route == "offline" {
				continue
			}
		}
		rt.mutex.RLock()
		pathMuted := now.Before(rt.pathMutes[entry.nodeID])
		staleVersion, stale := rt.stale[entry.nodeID]
		rt.mutex.RUnlock()
		if pathMuted || (stale && staleVersion >= entry.state.Version) {
			continue
		}
		for _, offer := range entry.state.Offers {
			if offer.CatalogKey != catalogKey || offer.Upstream != chosenUpstream || offer.Weight <= 0 || !containsString(offer.Models, modelName) {
				continue
			}
			rt.mutex.RLock()
			muted := now.Before(rt.mutes[offerKey(entry.nodeID, offer.ShareID)])
			rt.mutex.RUnlock()
			if muted {
				continue
			}
			output = append(output, candidate{nodeID: entry.nodeID, version: entry.state.Version, offer: offer})
		}
	}
	return output
}

// chooseUpstreams picks one upstream identity per catalog key: the one this
// router has installed itself, else the one most nodes offer, then the
// lower identity.
func (rt *runtime) chooseUpstreams() map[string]string {
	counts := map[string]map[string]int{}
	rt.mutex.RLock()
	for _, entry := range rt.states {
		seen := map[string]bool{}
		for _, offer := range entry.state.Offers {
			if seen[offer.Upstream] {
				continue
			}
			seen[offer.Upstream] = true
			if counts[offer.CatalogKey] == nil {
				counts[offer.CatalogKey] = map[string]int{}
			}
			counts[offer.CatalogKey][offer.Upstream]++
		}
	}
	rt.mutex.RUnlock()
	output := make(map[string]string, len(counts))
	for catalogKey, upstreams := range counts {
		if installed, ok := rt.service.installedUpstream(catalogKey); ok && upstreams[installed] > 0 {
			output[catalogKey] = installed
			continue
		}
		best, bestCount := "", -1
		for upstream, count := range upstreams {
			if count > bestCount || (count == bestCount && upstream < best) {
				best, bestCount = upstream, count
			}
		}
		output[catalogKey] = best
	}
	return output
}

// installedUpstream returns the upstream identity this router serves under
// a catalog key, if any.
func (s *Service) installedUpstream(catalogKey string) (string, bool) {
	if strings.HasPrefix(catalogKey, provider.TypeCustom+":") {
		return "custom:" + catalogKey, true
	}
	luaService := s.providers.LuaService()
	if luaService == nil {
		return "", false
	}
	plugin, err := luaService.Lookup(catalogKey)
	if err != nil {
		return "", false
	}
	return "plugin:" + plugin.ID + "#" + catalogKey, true
}

// rank orders candidates. Load per capacity unit is the score. Two offers
// drawn at random by weight lead, the lower score first; the rest follow by
// score. Random draws keep many origins from all picking the same idle
// offer while gossiped load is still a little old.
func (rt *runtime) rank(candidates []candidate) []candidate {
	if len(candidates) == 0 {
		return candidates
	}
	rt.mutex.RLock()
	for i := range candidates {
		estimate := max(candidates[i].offer.InFlight, rt.open[offerKey(candidates[i].nodeID, candidates[i].offer.ShareID)])
		candidates[i].score = float64(estimate+1) / float64(candidates[i].offer.Weight)
	}
	rt.mutex.RUnlock()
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

// weightedPick draws one index by offer weight, skipping one index.
func weightedPick(candidates []candidate, skip int) int {
	total := 0
	for i, current := range candidates {
		if i != skip {
			total += current.offer.Weight
		}
	}
	draw := rand.IntN(total)
	for i, current := range candidates {
		if i == skip {
			continue
		}
		if draw < current.offer.Weight {
			return i
		}
		draw -= current.offer.Weight
	}
	return len(candidates) - 1
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// Models returns the merged model list of a network: one entry
// per catalog key and model that any node offers.
func (s *Service) Models(networkID string) ([]models.ModelInfo, error) {
	rt := s.runtime(networkID)
	if rt == nil {
		return nil, apierrors.NewNotFoundError("network", networkID)
	}
	return rt.mergedModels(), nil
}

func (rt *runtime) mergedModels() []models.ModelInfo {
	upstreams := rt.chooseUpstreams()
	rt.mutex.RLock()
	nodeIDs := make([]string, 0, len(rt.states))
	for nodeID := range rt.states {
		nodeIDs = append(nodeIDs, nodeID)
	}
	sort.Strings(nodeIDs)
	merged := map[string]models.ModelInfo{}
	nodes := map[string]map[string]bool{}
	for _, nodeID := range nodeIDs {
		entry := rt.states[nodeID]
		catalog, ok := rt.catalogs[entry.state.CatalogDigest]
		if !ok {
			continue
		}
		for _, offer := range entry.state.Offers {
			if offer.Upstream != upstreams[offer.CatalogKey] {
				continue
			}
			for _, info := range catalog.Shares[offer.ShareID] {
				name := offer.CatalogKey + "/" + info.Name
				if _, exists := merged[name]; !exists {
					copied := info
					copied.Name = name
					merged[name] = copied
				}
				if nodes[name] == nil {
					nodes[name] = map[string]bool{}
				}
				nodes[name][nodeID] = true
			}
		}
	}
	rt.mutex.RUnlock()
	output := make([]models.ModelInfo, 0, len(merged))
	for name, info := range merged {
		count := len(nodes[name])
		info.Description = fmt.Sprintf("Offered by %d %s in %s.", count, plural(count, "node", "nodes"), rt.currentName())
		output = append(output, info)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Name < output[j].Name })
	return output
}

func plural(count int, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

func (rt *runtime) currentName() string {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	return rt.name
}
