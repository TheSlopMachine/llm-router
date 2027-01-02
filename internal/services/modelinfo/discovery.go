package modelinfo

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	stdErrors "errors"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/ranking"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// cacheEntry is one in-memory model list with its fetch times.
type cacheEntry struct {
	models    []models.ModelInfo
	cachedAt  time.Time
	expiresAt time.Time
}

// inflightCall tracks one in-progress upstream fetch so concurrent waiters
// share the leader's result, including its error, instead of stampeding.
type inflightCall struct {
	done chan struct{}
	err  error
}

// ModelView is a model merged with its admin override state. ProbeEndpoint
// is the endpoint a model test uses, chosen from the merged modalities.
// Rank is the model's place in the model ranking, 0 when unranked.
// Local reports that this router serves the model itself; Nodes counts the
// network peers that offer it under the same provider id. PriceSource says
// who states Pricing: the provider or the public catalog. It is empty
// without prices.
type ModelView struct {
	models.ModelInfo
	Disabled      bool    `json:"disabled"`
	Hidden        bool    `json:"hidden"`
	Custom        bool    `json:"custom"`
	ProbeEndpoint string  `json:"probe_endpoint"`
	Rank          float64 `json:"rank,omitempty"`
	Local         bool    `json:"local"`
	Nodes         int     `json:"nodes"`
	PriceSource   string  `json:"price_source,omitempty" enums:"provider,catalog"`
}

// The values of ModelView.PriceSource.
const (
	PriceSourceProvider = "provider"
	PriceSourceCatalog  = "catalog"
)

// PeerModel is a model network peers offer under a provider id, with the
// number of nodes that offer it.
type PeerModel struct {
	models.ModelInfo
	Nodes int
}

// SetPeerCatalog sets the source of the models peers offer (called once
// from server.New). Merged views list them beside the local models.
func (s *GormService) SetPeerCatalog(catalog func(providerID string) []PeerModel) {
	s.peerCatalog = catalog
}

// peerModels returns the models peers offer under a provider id.
func (s *GormService) peerModels(providerID string) []PeerModel {
	if s.peerCatalog == nil {
		return nil
	}
	return s.peerCatalog(providerID)
}

// PeekCard returns the card of one model without an upstream fetch: the
// local card first, else the card a peer offers.
func (s *GormService) PeekCard(ctx context.Context, providerID, modelName string) (models.ModelInfo, bool) {
	for _, info := range s.PeekModelInfos(ctx, providerID) {
		if info.Name == modelName {
			return info, true
		}
	}
	for _, peer := range s.peerModels(providerID) {
		if peer.Name == modelName {
			return peer.ModelInfo, true
		}
	}
	return models.ModelInfo{}, false
}

// networkBacked reports a provider row that only network peers serve: it
// has no local model list.
func (s *GormService) networkBacked(ctx context.Context, providerID string) bool {
	instance, err := s.providerService.Get(ctx, providerID)
	return err == nil && instance.TypeKey == provider.TypeNetwork
}

// wireDiscovery attaches the discovery dependencies of the GORM service:
// the provider registry for backend resolution, the credential pool for
// Go discovery fetches, and the memory cache TTL. Called once from
// NewGorm; construction performs no I/O.
func (s *GormService) wireDiscovery(providerService *provider.GormService, credentialService *credential.GormService, cacheTTL time.Duration) {
	if cacheTTL == 0 {
		cacheTTL = 1 * time.Hour
	}
	s.providerService = providerService
	s.credentialService = credentialService
	s.cacheTTL = cacheTTL
	s.cache = make(map[string]cacheEntry)
	s.inflight = make(map[string]*inflightCall)
}

// SetLogger wires structured logging (called once from server.New).
func (s *GormService) SetLogger(l *slog.Logger) { s.logger = l }

// SetRanking sets the model ranking the merged views rank and sort by
// (called once from server.New). Without it views carry no rank.
func (s *GormService) SetRanking(rankingService *ranking.Service) { s.ranking = rankingService }

// SetPriceCatalog sets the source of public list prices by model name (called
// once from server.New). Without it views carry only the prices of the provider.
func (s *GormService) SetPriceCatalog(find func(modelName string) *models.ModelPricing) {
	s.priceCatalog = find
}

// priceViews names the source of each view's prices and fills missing ones
// from the public catalog, in the order the accounting uses.
func (s *GormService) priceViews(views []ModelView) {
	for index := range views {
		view := &views[index]
		if view.Pricing != nil {
			view.PriceSource = PriceSourceProvider
			continue
		}
		if s.priceCatalog == nil {
			continue
		}
		if view.Pricing = s.priceCatalog(view.Name); view.Pricing != nil {
			view.PriceSource = PriceSourceCatalog
		}
	}
}

// Positions returns where the given models sit in the model ranking: the
// rank, or a place next to the model their card names. Models without a
// place are missing from the result.
func (s *GormService) Positions(ctx context.Context, modelIDs []models.ModelId) map[models.ModelId]float64 {
	table := s.ranking.Current()
	if table == nil {
		return nil
	}
	positions := make(map[models.ModelId]float64, len(modelIDs))
	anchored := map[string]map[string]float64{}
	for _, modelID := range modelIDs {
		providerID, modelName, err := modelID.Parse()
		if err != nil {
			continue
		}
		if rank, ok := table.Rank(modelName); ok {
			positions[modelID] = float64(rank)
			continue
		}
		byName, ok := anchored[providerID]
		if !ok {
			byName = s.anchoredPositions(ctx, table, providerID)
			anchored[providerID] = byName
		}
		if position := byName[modelName]; position > 0 {
			positions[modelID] = position
		}
	}
	return positions
}

// anchoredPositions places the cached models of one provider by name.
func (s *GormService) anchoredPositions(ctx context.Context, table *ranking.Table, providerID string) map[string]float64 {
	catalog := s.PeekModelInfos(ctx, providerID)
	for _, peer := range s.peerModels(providerID) {
		catalog = append(catalog, peer.ModelInfo)
	}
	positions, _ := table.Positions(catalog)
	byName := make(map[string]float64, len(catalog))
	for index, model := range catalog {
		if byName[model.Name] == 0 {
			byName[model.Name] = positions[index]
		}
	}
	return byName
}

// warnUnresolvedAnchors names the models of a fresh list whose rank anchor
// leads to no ranked model.
func (s *GormService) warnUnresolvedAnchors(providerID string, modelInfos []models.ModelInfo) {
	if s.logger == nil {
		return
	}
	_, unresolved := s.ranking.Current().Positions(modelInfos)
	for _, modelName := range unresolved {
		s.logger.Warn("Model rank anchor leads nowhere", "provider_id", providerID, "model", modelName, "operation", "rank")
	}
}

// finishViews sets each view's prices and rank. With the provider's sort
// switch on, it orders the views best first; unranked views follow in their
// order.
func (s *GormService) finishViews(ctx context.Context, providerID string, views []ModelView) ([]ModelView, error) {
	s.priceViews(views)
	table := s.ranking.Current()
	if table == nil {
		return views, nil
	}
	catalog := make([]models.ModelInfo, len(views))
	for index := range views {
		catalog[index] = views[index].ModelInfo
	}
	positions, _ := table.Positions(catalog)
	for index := range views {
		views[index].Rank = positions[index]
	}
	instance, err := s.providerService.Get(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if sorted, _ := instance.Config[provider.SortModelsKey].(bool); sorted {
		slices.SortStableFunc(views, func(first, second ModelView) int {
			return ranking.ComparePositions(first.Rank, second.Rank)
		})
	}
	return views, nil
}

// PeekModelInfos returns the cached model list without triggering an upstream
// fetch; stale entries count, and a memory miss hydrates from the persisted
// snapshot. A true miss returns nil — callers that merely display a count must
// not ping the provider.
func (s *GormService) PeekModelInfos(ctx context.Context, providerID string) []models.ModelInfo {
	s.mu.RLock()
	entry, ok := s.cache[providerID]
	s.mu.RUnlock()
	if ok {
		if s.logger != nil {
			s.logger.Debug("Model cache peek hit", "provider_id", providerID, "count", len(entry.models))
		}
		return stripModalityCapabilities(entry.models)
	}
	modelList, cachedAt, err := s.GetSnapshot(ctx, providerID)
	if err != nil {
		if s.logger != nil {
			if stdErrors.Is(err, apierrors.ErrNotFound) {
				s.logger.Debug("Model cache peek miss", "provider_id", providerID, "operation", "snapshot")
			} else {
				s.logger.Warn("Model cache peek fails", "provider_id", providerID, "operation", "snapshot", "error", err)
			}
		}
		return nil
	}
	s.mu.Lock()
	s.cache[providerID] = cacheEntry{
		models:    modelList,
		cachedAt:  cachedAt,
		expiresAt: cachedAt.Add(s.cacheTTL),
	}
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Debug("Model cache peek hydrated", "provider_id", providerID, "count", len(modelList))
	}
	return stripModalityCapabilities(modelList)
}

// modalityCapabilities are capability chips duplicated by the modalities column.
var modalityCapabilities = map[string]bool{"vision": true, "audio": true}

// stripModalityCapabilities drops modality-duplicate chips. Capabilities render in
// their own column; modalities render separately. Copies: cached slices
// stay untouched.
func stripModalityCapabilities(modelList []models.ModelInfo) []models.ModelInfo {
	output := make([]models.ModelInfo, 0, len(modelList))
	for _, model := range modelList {
		if len(model.Capabilities) == 0 {
			output = append(output, model)
			continue
		}
		kept := make([]string, 0, len(model.Capabilities))
		for _, c := range model.Capabilities {
			if !modalityCapabilities[c] {
				kept = append(kept, c)
			}
		}
		model.Capabilities = kept
		output = append(output, model)
	}
	return output
}

// WarmMissing creates model caches for providers that have none. Runs in the
// background at startup; providers with models_auto_sync off are skipped, and
// refresh afterwards stays opt-in (models_auto_sync) or manual.
func (s *GormService) WarmMissing(ctx context.Context) {
	providers, err := s.providerService.List(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Model cache warm list fails", "operation", "list providers", "error", err)
		}
		return
	}
	for _, providerInstance := range providers {
		if ctx.Err() != nil {
			if s.logger != nil {
				s.logger.Debug("Model cache warm canceled", "operation", "warm", "error", ctx.Err())
			}
			return
		}
		if providerInstance.Disabled {
			if s.logger != nil {
				s.logger.Debug("Model cache warm skipped disabled provider", "provider_id", providerInstance.ID, "operation", "warm")
			}
			continue
		}
		cached := s.PeekModelInfos(ctx, providerInstance.ID)
		if len(cached) > 0 {
			if s.logger != nil {
				s.logger.Debug("Model cache warm skipped cached provider", "provider_id", providerInstance.ID, "operation", "warm", "count", len(cached))
			}
			continue
		}
		if autoSync, _ := providerInstance.Config[provider.ModelsAutoSyncKey].(bool); !autoSync {
			if s.logger != nil {
				s.logger.Debug("Model cache warm skipped auto-sync disabled", "provider_id", providerInstance.ID, "operation", "warm")
			}
			continue
		}
		if _, err := s.GetModelInfos(ctx, providerInstance.ID); err != nil {
			s.logProviderFailure(ctx, "Model cache warm fails", err, "provider_id", providerInstance.ID, "operation", "warm")
		}
	}
}

func (s *GormService) autoSyncEnabled(ctx context.Context, providerID string) (bool, error) {
	if s.providerService == nil {
		return false, nil
	}
	instance, err := s.providerService.Get(ctx, providerID)
	if err != nil {
		return false, err
	}
	enabled, _ := instance.Config[provider.ModelsAutoSyncKey].(bool)
	return enabled, nil
}

// GetModelInfos retrieves all model metadata for a provider. It serves fresh
// in-memory or persisted snapshots first; when expired or missing, it fetches
// from upstream only when config.models_auto_sync is enabled.
func (s *GormService) GetModelInfos(ctx context.Context, providerID string) ([]models.ModelInfo, error) {
	s.mu.RLock()
	entry, exists := s.cache[providerID]
	hit := exists && util.Now().Before(entry.expiresAt)
	s.mu.RUnlock()
	if hit {
		if s.logger != nil {
			s.logger.Debug("Model cache hit", "provider_id", providerID, "count", len(entry.models))
		}
		return stripModalityCapabilities(entry.models), nil
	}
	if !exists {
		modelList, cachedAt, err := s.GetSnapshot(ctx, providerID)
		if err == nil {
			hydrated := cacheEntry{
				models:    modelList,
				cachedAt:  cachedAt,
				expiresAt: cachedAt.Add(s.cacheTTL),
			}
			s.mu.Lock()
			if current, ok := s.cache[providerID]; ok && !current.cachedAt.Before(cachedAt) {
				entry = current
			} else {
				s.cache[providerID] = hydrated
				entry = hydrated
			}
			s.mu.Unlock()
			exists = true
			if util.Now().Before(entry.expiresAt) {
				if s.logger != nil {
					s.logger.Debug("Model cache hit", "provider_id", providerID, "operation", "snapshot", "count", len(entry.models))
				}
				return stripModalityCapabilities(entry.models), nil
			}
		} else if !stdErrors.Is(err, apierrors.ErrNotFound) && s.logger != nil {
			s.logger.Warn("Model cache hydrate fails", "provider_id", providerID, "operation", "snapshot", "error", err)
		}
	}

	autoSync, err := s.autoSyncEnabled(ctx, providerID)
	if err != nil {
		s.logProviderFailure(ctx, "Model discovery provider lookup fails", err, "provider_id", providerID, "operation", "resolve")
		return nil, fmt.Errorf("provider lookup failed: %w", err)
	}
	if !autoSync {
		if s.logger != nil {
			s.logger.Debug("Model discovery skipped: auto-sync disabled", "provider_id", providerID, "count", len(entry.models))
		}
		if exists {
			return stripModalityCapabilities(entry.models), nil
		}
		return []models.ModelInfo{}, nil
	}

	if s.logger != nil {
		if exists {
			s.logger.Debug("Model cache expired", "provider_id", providerID, "count", len(entry.models))
		} else {
			s.logger.Debug("Model cache miss", "provider_id", providerID, "operation", "fetch")
		}
	}

	s.mu.Lock()
	call, exists := s.inflight[providerID]
	if exists {
		s.mu.Unlock()
		if s.logger != nil {
			s.logger.Debug("Model discovery coalesced", "provider_id", providerID, "operation", "wait")
		}
		select {
		case <-call.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		s.mu.RLock()
		defer s.mu.RUnlock()
		if entry, exists := s.cache[providerID]; exists {
			if s.logger != nil {
				s.logger.Debug("Model discovery waiter hit", "provider_id", providerID, "count", len(entry.models))
			}
			return stripModalityCapabilities(entry.models), nil
		}
		if call.err != nil {
			if s.logger != nil {
				s.logger.Debug("Model discovery waiter fails", "provider_id", providerID, "operation", "wait", "error", call.err)
			}
			return nil, call.err
		}
		if s.logger != nil {
			s.logger.Warn("Model discovery waiter fails", "provider_id", providerID, "operation", "wait", "error", "missing cache entry")
		}
		return nil, fmt.Errorf("fetch failed for provider %s", providerID)
	}

	call = &inflightCall{done: make(chan struct{})}
	s.inflight[providerID] = call
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Debug("Model discovery started", "provider_id", providerID, "operation", "fetch")
	}

	// Ensure waiters unblock and the inflight slot clears even if fetchAndCache panics.
	defer func() {
		s.mu.Lock()
		delete(s.inflight, providerID)
		s.mu.Unlock()
		close(call.done)
	}()
	modelInfos, err := s.fetchAndCache(ctx, providerID)
	call.err = err
	return modelInfos, err
}

// GetModelInfo retrieves metadata for a specific model.
func (s *GormService) GetModelInfo(ctx context.Context, modelID models.ModelId) (*models.ModelInfo, error) {
	providerID, modelName, err := modelID.Parse()
	if err != nil {
		return nil, err
	}

	modelInfos, err := s.GetModelInfos(ctx, providerID)
	if err != nil {
		return nil, err
	}

	for i := range modelInfos {
		if modelInfos[i].Name == modelName {
			return &modelInfos[i], nil
		}
	}

	return nil, fmt.Errorf("model %q not found for provider %s", modelName, providerID)
}

// GetModels retrieves just the model names for a provider.
func (s *GormService) GetModels(ctx context.Context, providerID string) ([]string, error) {
	modelInfos, err := s.GetModelInfos(ctx, providerID)
	if err != nil {
		return nil, err
	}

	names := make([]string, len(modelInfos))
	for i, m := range modelInfos {
		names[i] = m.Name
	}
	return names, nil
}

// takesCredentials reports whether a Lua plugin type needs credentials: it
// declares a credential schema or a sign-in flow. Keyless plugins declare
// neither.
func (s *GormService) takesCredentials(typeKey string) bool {
	if s.providerService == nil || s.providerService.LuaService() == nil {
		return false
	}
	return s.providerService.LuaService().CredentialsEnabled(typeKey)
}

// awaitingCredentials: a credentialed Lua provider with no credential has
// nothing to list. Discovery skips the plugin, and the dashboard view shows no
// upstream models (a list cached while a key existed included).
func (s *GormService) awaitingCredentials(ctx context.Context, providerID string) bool {
	resolved, err := provider.Resolve(s.providerService, ctx, providerID)
	if err != nil || !resolved.IsLua() || !s.takesCredentials(resolved.Instance.TypeKey) {
		return false
	}
	credentials, err := s.credentialService.ListByProvider(ctx, providerID)
	return err == nil && len(credentials) == 0
}

// logProviderFailure records a failed provider lookup during discovery. A
// disabled plugin is the operator's choice and logs at debug. Any other cause
// warns.
func (s *GormService) logProviderFailure(ctx context.Context, message string, err error, arguments ...any) {
	if s.logger == nil {
		return
	}
	level := slog.LevelWarn
	if stdErrors.Is(err, luaplugin.ErrPluginDisabled) {
		level = slog.LevelDebug
	}
	s.logger.Log(ctx, level, message, append(arguments, "error", err)...)
}

// fetchAndCache fetches model metadata from the provider backend and caches it.
func (s *GormService) fetchAndCache(ctx context.Context, providerID string) ([]models.ModelInfo, error) {
	resolved, err := provider.Resolve(s.providerService, ctx, providerID)
	if err != nil {
		s.logProviderFailure(ctx, "Model discovery provider lookup fails", err, "provider_id", providerID, "operation", "resolve")
		return nil, fmt.Errorf("provider lookup failed: %w", err)
	}
	instance := resolved.Instance
	config := instance.Config

	credentials, err := s.credentialService.ListByProvider(ctx, providerID)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Model discovery credential list fails", "provider_id", providerID, "operation", "list credentials", "error", err)
		}
		return nil, fmt.Errorf("list credentials for provider %s: %w", instance.Name, err)
	}
	// Lua plugins select their own discovery credential internally: one
	// call serves every case, credentialed or not. The provider ID scopes
	// credentials.list() to this provider's rows.
	if resolved.IsLua() {
		if len(credentials) == 0 && s.takesCredentials(instance.TypeKey) {
			if s.logger != nil {
				s.logger.Debug("Model discovery skipped: no credentials", "provider_id", providerID)
			}
			return []models.ModelInfo{}, nil
		}
		modelInfos, err := s.providerService.LuaService().GetModelInfos(ctx, providerID, instance.TypeKey, config)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("Model discovery fails", "provider_id", providerID, "operation", "lua", "error", err)
			}
			return nil, fmt.Errorf("provider %q discovery: %w", providerID, err)
		}
		if s.logger != nil {
			s.logger.Debug("Model discovery succeeded", "provider_id", providerID, "operation", "lua", "count", len(modelInfos))
		}
		return s.store(ctx, providerID, modelInfos), nil
	}
	var modelInfos []models.ModelInfo
	var lastErr error

	fetch := func(credential *models.Credential) ([]models.ModelInfo, error) {
		return safeGetModelInfos(ctx, resolved.Go, credential, config)
	}

	// Credential-free fetch first for backends that do not need credentials
	// for discovery, such as keyless plugins.
	if len(credentials) == 0 {
		modelInfos, lastErr = fetch(nil)
		if lastErr == nil {
			if s.logger != nil {
				s.logger.Debug("Model discovery succeeded", "provider_id", providerID, "operation", "no credential", "count", len(modelInfos))
			}
			return s.store(ctx, providerID, modelInfos), nil
		}
		if s.logger != nil {
			s.logger.Warn("Model discovery fails", "provider_id", providerID, "operation", "no credential", "count", 1, "error", lastErr)
		}
		return nil, fmt.Errorf("no credentials available for provider %s: %w", instance.Name, lastErr)
	}

	for index, credential := range credentials {
		modelInfos, lastErr = fetch(credential)
		if lastErr == nil {
			if s.logger != nil {
				s.logger.Debug("Model discovery succeeded", "provider_id", providerID, "operation", "fetch", "count", len(modelInfos))
			}
			return s.store(ctx, providerID, modelInfos), nil
		}
		if s.logger != nil {
			s.logger.Debug("Model discovery attempt fails", "provider_id", providerID, "operation", "fetch", "count", index+1, "error", lastErr)
		}
	}

	if s.logger != nil {
		s.logger.Warn("Model discovery fails", "provider_id", providerID, "operation", "fetch", "count", len(credentials), "error", lastErr)
	}
	return nil, fmt.Errorf("provider %q discovery: %w", providerID, lastErr)
}

func safeGetModelInfos(
	ctx context.Context,
	adapter provider.GoAdapter,
	credential *models.Credential,
	providerConfig map[string]any,
) (modelInfos []models.ModelInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("adapter GetModelInfos panicked: %v", r)
		}
	}()

	return adapter.GetModelInfos(ctx, credential, providerConfig)
}

// Refresh forces an upstream fetch and stores it. The previous cache is
// kept when the fetch fails: until a new list arrives the old one counts
// as current.
func (s *GormService) Refresh(ctx context.Context, providerID string) ([]models.ModelInfo, error) {
	if s.logger != nil {
		s.logger.Debug("Model refresh started", "provider_id", providerID, "operation", "refresh")
	}
	modelInfos, err := s.fetchAndCache(ctx, providerID)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Model refresh fails", "provider_id", providerID, "operation", "refresh", "error", err)
		}
		return nil, err
	}
	if s.logger != nil {
		s.logger.Debug("Model refresh succeeded", "provider_id", providerID, "operation", "refresh", "count", len(modelInfos))
	}
	return modelInfos, nil
}

// mergeRetained refreshes known models from the fresh fetch and appends
// names the fetch introduces. Names the fresh fetch omits are retained:
// eviction of models the upstream drops is request-driven, not
// fetch-driven. Manual and custom models live in the overrides table and
// never pass through here.
func (s *GormService) mergeRetained(ctx context.Context, providerID string, fresh []models.ModelInfo) []models.ModelInfo {
	existing := s.PeekModelInfos(ctx, providerID)
	if len(existing) == 0 {
		if s.logger != nil {
			s.logger.Debug("Model merge skipped", "provider_id", providerID, "operation", "merge", "count", len(fresh))
		}
		return fresh
	}
	byName := make(map[string]models.ModelInfo, len(fresh))
	for _, model := range fresh {
		byName[model.Name] = model
	}
	merged := make([]models.ModelInfo, 0, len(existing)+len(fresh))
	seen := make(map[string]bool, len(existing))
	for _, model := range existing {
		if updated, ok := byName[model.Name]; ok {
			merged = append(merged, updated)
		} else {
			merged = append(merged, model)
		}
		seen[model.Name] = true
	}
	for _, model := range fresh {
		if !seen[model.Name] {
			merged = append(merged, model)
			seen[model.Name] = true
		}
	}
	if s.logger != nil {
		s.logger.Debug("Model merge completed", "provider_id", providerID, "operation", "merge", "count", len(merged))
	}
	return merged
}

// MergedView merges the cached upstream model list with admin overrides:
// disabled models are flagged, custom models appended, display metadata applied.
// Hydrates from the persisted snapshot first and fetches from the upstream on
// cache miss or expiry only when config.models_auto_sync is enabled.
//
// The view lists the models network peers offer under the same provider id
// too: Local and Nodes say who serves each one.
func (s *GormService) MergedView(ctx context.Context, providerID string) ([]ModelView, error) {
	var modelList []models.ModelInfo
	if !s.networkBacked(ctx, providerID) && !s.awaitingCredentials(ctx, providerID) {
		list, err := s.GetModelInfos(ctx, providerID)
		if err != nil {
			return nil, err
		}
		modelList = list
	}
	overrides, err := s.ListOverrides(ctx, providerID)
	if err != nil {
		return nil, err
	}
	return s.finishViews(ctx, providerID, mergeModelViews(modelList, s.peerModels(providerID), overrides))
}

// PeekMergedView is MergedView over the cache (stale entries count) with no
// upstream fetch. Browsing paths use it: upstream sync is opt-in
// (models_auto_sync) or an explicit user action.
func (s *GormService) PeekMergedView(ctx context.Context, providerID string) ([]ModelView, error) {
	overrides, err := s.ListOverrides(ctx, providerID)
	if err != nil {
		return nil, err
	}
	var modelList []models.ModelInfo
	if !s.networkBacked(ctx, providerID) {
		modelList = s.PeekModelInfos(ctx, providerID)
	}
	return s.finishViews(ctx, providerID, mergeModelViews(modelList, s.peerModels(providerID), overrides))
}

// mergeModelViews lists the local models, then the models only peers offer,
// with the admin overrides applied to both.
func mergeModelViews(modelList []models.ModelInfo, peers []PeerModel, overrides []*models.ModelOverride) []ModelView {
	byName := make(map[string]*models.ModelOverride, len(overrides))
	for _, override := range overrides {
		byName[override.Name] = override
	}
	nodes := make(map[string]int, len(peers))
	for _, peer := range peers {
		nodes[peer.Name] = peer.Nodes
	}
	type listed struct {
		info  models.ModelInfo
		local bool
	}
	combined := make([]listed, 0, len(modelList)+len(peers))
	localNames := make(map[string]bool, len(modelList))
	for _, model := range modelList {
		combined = append(combined, listed{info: model, local: true})
		localNames[model.Name] = true
	}
	for _, peer := range peers {
		if !localNames[peer.Name] {
			combined = append(combined, listed{info: peer.ModelInfo})
		}
	}
	views := make([]ModelView, 0, len(combined)+len(overrides))
	for _, entry := range combined {
		model := entry.info
		view := ModelView{ModelInfo: model, Local: entry.local, Nodes: nodes[model.Name]}
		if override, ok := byName[model.Name]; ok {
			view.Disabled = override.Disabled
			view.Hidden = override.Hidden
			view.Custom = override.Custom
			if override.DisplayName != "" {
				view.DisplayName = override.DisplayName
			}
			if len(override.Capabilities) > 0 {
				view.Capabilities = override.Capabilities
			}
			if len(override.InputModalities) > 0 {
				view.InputModalities = override.InputModalities
			}
			if len(override.OutputModalities) > 0 {
				view.OutputModalities = override.OutputModalities
			}
			delete(byName, model.Name)
		}
		view.ProbeEndpoint = view.ModelInfo.ProbeEndpoint()
		views = append(views, view)
	}
	for _, override := range byName {
		if !override.Custom {
			continue
		}
		model := models.ModelInfo{
			Name:         override.Name,
			DisplayName:  override.DisplayName,
			Capabilities: override.Capabilities,
		}
		model.DeriveCapabilities()
		views = append(views, ModelView{
			ModelInfo:     model,
			Disabled:      override.Disabled,
			Hidden:        override.Hidden,
			Custom:        true,
			ProbeEndpoint: model.ProbeEndpoint(),
			Local:         true,
		})
	}
	return views
}

func (s *GormService) store(ctx context.Context, providerID string, fresh []models.ModelInfo) []models.ModelInfo {
	modelInfos := stripModalityCapabilities(s.mergeRetained(ctx, providerID, fresh))
	for i := range modelInfos {
		modelInfos[i].DeriveCapabilities()
	}
	s.warnUnresolvedAnchors(providerID, modelInfos)
	now := util.Now()
	entry := cacheEntry{
		models:    modelInfos,
		cachedAt:  now,
		expiresAt: now.Add(s.cacheTTL),
	}

	s.mu.Lock()
	s.cache[providerID] = entry
	s.mu.Unlock()

	if err := s.PutSnapshot(ctx, providerID, modelInfos, now); err != nil {
		if s.logger != nil {
			s.logger.Error("Model cache persist fails", "provider_id", providerID, "operation", "snapshot", "error", err)
		}
	} else if s.logger != nil {
		s.logger.Debug("Model cache stored", "provider_id", providerID, "operation", "snapshot", "count", len(modelInfos))
	}

	return modelInfos
}

// InvalidateProvider clears the memory cache and the persisted snapshot of
// one provider. A missing snapshot succeeds: invalidation is idempotent.
func (s *GormService) InvalidateProvider(ctx context.Context, providerID string) error {
	s.mu.Lock()
	delete(s.cache, providerID)
	s.mu.Unlock()
	if err := s.DeleteSnapshot(ctx, providerID); err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			if s.logger != nil {
				s.logger.Debug("Model cache invalidated", "provider_id", providerID, "operation", "invalidate")
			}
			return nil
		}
		if s.logger != nil {
			s.logger.Warn("Model cache invalidate fails", "provider_id", providerID, "operation", "invalidate", "error", err)
		}
		return err
	}
	if s.logger != nil {
		s.logger.Debug("Model cache invalidated", "provider_id", providerID, "operation", "invalidate")
	}
	return nil
}

// InvalidateAll clears the memory cache and every persisted snapshot.
func (s *GormService) InvalidateAll(ctx context.Context) error {
	s.mu.Lock()
	s.cache = make(map[string]cacheEntry)
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Debug("Model cache invalidate started", "operation", "invalidate all")
	}
	providers, err := s.providerService.List(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Model cache invalidate fails", "operation", "list providers", "error", err)
		}
		return err
	}
	for _, provider := range providers {
		if err := s.InvalidateProvider(ctx, provider.ID); err != nil {
			if s.logger != nil {
				s.logger.Warn("Model cache invalidate fails", "provider_id", provider.ID, "operation", "invalidate", "error", err)
			}
			return err
		}
	}
	if s.logger != nil {
		s.logger.Debug("Model cache invalidate succeeded", "operation", "invalidate all", "count", len(providers))
	}
	return nil
}
