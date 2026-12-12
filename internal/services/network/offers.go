package network

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// offerLoop rebuilds the local offers and state on a timer and on demand.
// Rebuilding on a timer covers every input without hooks: parks that end by
// expiry, health verdicts, credential and model changes.
func (rt *runtime) offerLoop() {
	ticker := time.NewTicker(offerInterval)
	defer ticker.Stop()
	for {
		if err := rt.publishLocalState(rt.ctx); err != nil && !errors.Is(err, context.Canceled) {
			rt.service.logger.Warn("Local network state fails", "network_id", rt.id, "error", err)
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		case <-rt.offersDirty:
		}
	}
}

// buildOffers derives the offers and catalog of this node from its shares.
func (rt *runtime) buildOffers(ctx context.Context) ([]Offer, Catalog, error) {
	shares, err := rt.service.store.shares(ctx, rt.id)
	if err != nil {
		return nil, Catalog{}, err
	}
	offers := []Offer{}
	catalog := Catalog{Shares: map[string][]models.ModelInfo{}}
	for _, stored := range shares {
		instance, err := rt.service.providers.Get(ctx, stored.ProviderID)
		if err != nil {
			if errors.Is(err, apierrors.ErrNotFound) {
				continue
			}
			return nil, Catalog{}, err
		}
		if unshareable(instance.TypeKey) || instance.Disabled {
			continue
		}
		upstream, catalogKey, ok := rt.service.upstreamOf(instance)
		if !ok {
			continue
		}
		infos, err := rt.service.sharedModels(ctx, instance.ID, stored)
		if err != nil {
			return nil, Catalog{}, err
		}
		weight := 1
		if rt.service.providers.CredentialsEnabled(instance.TypeKey) {
			free, _, err := rt.service.shareKeys(ctx, instance, stored)
			if err != nil {
				return nil, Catalog{}, err
			}
			weight = free
		}
		names := make([]string, 0, len(infos))
		for _, info := range infos {
			names = append(names, info.Name)
		}
		rt.mutex.RLock()
		inFlight := rt.inFlight[stored.ID]
		rt.mutex.RUnlock()
		offers = append(offers, Offer{
			ShareID:    stored.ID,
			ProviderID: instance.ID,
			Upstream:   upstream,
			CatalogKey: catalogKey,
			Models:     names,
			Weight:     weight,
			InFlight:   inFlight,
		})
		catalog.Shares[stored.ID] = infos
	}
	return offers, catalog, nil
}

// upstreamOf names the service behind a provider across routers. A type
// key alone is unique only inside one router, so plugin providers add the
// plugin identity. Custom providers merge by provider id.
func (s *Service) upstreamOf(instance *models.ProviderInstance) (string, string, bool) {
	if instance.TypeKey == provider.TypeCustom {
		return "custom:" + instance.ID, instance.ID, true
	}
	luaService := s.providers.LuaService()
	if luaService == nil {
		return "", "", false
	}
	plugin, err := luaService.Lookup(instance.TypeKey)
	if err != nil {
		return "", "", false
	}
	return "plugin:" + plugin.ID + "#" + instance.TypeKey, instance.TypeKey, true
}

// sharedModels returns the enabled models of a provider the share covers.
// It reads the cached catalog only: offering never calls the upstream.
func (s *Service) sharedModels(ctx context.Context, providerID string, stored share) ([]models.ModelInfo, error) {
	overrides, err := s.modelInfo.ListOverrides(ctx, providerID)
	if err != nil {
		return nil, err
	}
	disabled := map[string]bool{}
	for _, override := range overrides {
		if override.Disabled {
			disabled[override.Name] = true
		}
	}
	picked := map[string]bool{}
	for _, name := range stored.models {
		picked[name] = true
	}
	output := []models.ModelInfo{}
	for _, info := range s.modelInfo.PeekModelInfos(ctx, providerID) {
		if disabled[info.Name] || (!stored.AllModels && !picked[info.Name]) {
			continue
		}
		output = append(output, info)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Name < output[j].Name })
	return output, nil
}

// publishLocalState signs a new local state when anything in it changed.
func (rt *runtime) publishLocalState(ctx context.Context) error {
	rt.publishMutex.Lock()
	defer rt.publishMutex.Unlock()
	if rt.isRemoved() {
		return nil
	}
	offers, catalog, err := rt.buildOffers(ctx)
	if err != nil {
		return err
	}
	digest, err := catalog.digest()
	if err != nil {
		return err
	}
	invites, err := rt.service.store.invites(ctx, rt.id)
	if err != nil {
		return err
	}
	now := time.Now()
	openInvites := []OpenInvite{}
	for _, invite := range invites {
		if now.Before(invite.ExpiresAt) && invite.UsesLeft > 0 {
			openInvites = append(openInvites, OpenInvite{ID: invite.ID, PublicKey: invite.PublicKey, ExpiresAt: invite.ExpiresAt})
		}
	}
	rt.mutex.Lock()
	dialers := []string{}
	for nodeID, at := range rt.inboundDialers {
		if now.Sub(at) < dialerMemory {
			dialers = append(dialers, nodeID)
		}
	}
	sort.Strings(dialers)
	links := make([]string, 0, len(rt.links))
	for nodeID := range rt.links {
		links = append(links, nodeID)
	}
	sort.Strings(links)
	state := NodeState{
		NetworkID:      rt.id,
		NodeID:         rt.identity.NodeID,
		RouterVersion:  rt.service.routerVersion,
		Address:        rt.address,
		InboundDialers: dialers,
		Links:          links,
		Offers:         offers,
		CatalogDigest:  digest,
		OpenInvites:    openInvites,
	}
	previous, had := rt.states[rt.identity.NodeID]
	if had {
		comparable := previous.state
		comparable.Version = 0
		if equalJSON(comparable, state) {
			rt.mutex.Unlock()
			return nil
		}
	}
	state.Version = now.UnixNano()
	if had && state.Version <= previous.state.Version {
		state.Version = previous.state.Version + 1
	}
	signed, err := signState(rt.identity, state)
	if err != nil {
		rt.mutex.Unlock()
		return err
	}
	addressChanged := !had || previous.state.Address != state.Address
	rt.states[rt.identity.NodeID] = &stateEntry{state: state, signed: signed, persistedAt: now, persisted: state.Address}
	rt.localInvites = openInvites
	rt.catalogs[digest] = catalog
	rt.mutex.Unlock()
	if addressChanged {
		if err := rt.service.store.putState(ctx, rt.id, rt.identity.NodeID, signed); err != nil {
			return err
		}
	}
	rt.service.catalogChanged(rt)
	rt.notifyChanged()
	return nil
}

// countTraffic adds one request to the counters of a peer.
func (rt *runtime) countTraffic(peerID string, served, sent, failed bool) {
	if peerID == "" || peerID == rt.identity.NodeID {
		return
	}
	rt.mutex.Lock()
	defer rt.mutex.Unlock()
	counter := rt.traffic[peerID]
	if counter == nil {
		counter = &trafficCounter{}
		rt.traffic[peerID] = counter
	}
	if served {
		counter.served++
	}
	if sent {
		counter.sent++
	}
	if failed {
		counter.failed++
	}
}

// trafficLoop flushes traffic counters and prunes old hours.
func (rt *runtime) trafficLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		}
		rt.flushTraffic(rt.ctx)
		if err := rt.service.store.pruneTraffic(rt.ctx, time.Now().Add(-7*24*time.Hour)); err != nil {
			rt.service.logger.Debug("Network traffic prune fails", "network_id", rt.id, "error", err)
		}
	}
}

func (rt *runtime) flushTraffic(ctx context.Context) {
	rt.mutex.Lock()
	pending := rt.traffic
	rt.traffic = map[string]*trafficCounter{}
	rt.mutex.Unlock()
	hour := time.Now().UTC().Truncate(time.Hour)
	for peerID, counter := range pending {
		row := record.NetworkPeerTraffic{NetworkID: rt.id, NodeID: peerID, Hour: hour, Served: counter.served, Sent: counter.sent, Failed: counter.failed}
		if err := rt.service.store.addTraffic(ctx, row); err != nil {
			rt.service.logger.Debug("Network traffic store fails", "network_id", rt.id, "peer_node_id", peerID, "error", err)
		}
	}
}

// servedByShare returns requests each share served since the runtime
// started. The Network page shows them beside the share.
func (rt *runtime) servedByShare() map[string]int64 {
	rt.mutex.RLock()
	defer rt.mutex.RUnlock()
	output := make(map[string]int64, len(rt.shareServed))
	for shareID, count := range rt.shareServed {
		output[shareID] = count
	}
	return output
}
