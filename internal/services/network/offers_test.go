package network

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

func TestBuildOffersPublishStateAndTraffic(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	networkRuntime := node.service.runtime(networkID)

	// Disabled provider is omitted from offers.
	disabledProv, err := node.providers.Create(ctx, provider.CreateOptions{
		Name:    "disabled-pool",
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://disabled.example/v1"},
	})
	if err != nil {
		t.Fatalf("create disabled provider: %v", err)
	}
	disabledFlag := true
	if _, err := node.providers.Update(ctx, disabledProv.ID, provider.UpdateOptions{
		Name:     disabledProv.Name,
		Config:   disabledProv.Config,
		Disabled: &disabledFlag,
	}); err != nil {
		t.Fatalf("disable provider: %v", err)
	}
	if _, err := node.service.CreateShare(ctx, networkID, models.NetworkShareInput{
		ProviderID:     disabledProv.ID,
		AllModels:      true,
		AllCredentials: true,
	}); err != nil {
		t.Fatalf("share disabled provider: %v", err)
	}

	// Enabled provider with picked models and disabled model override.
	enabledProv, err := node.providers.Create(ctx, provider.CreateOptions{
		Name:    "active-pool",
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://active.example/v1"},
	})
	if err != nil {
		t.Fatalf("create active provider: %v", err)
	}
	cred, err := node.creds.Add(ctx, credential.AddOptions{
		ProviderID: enabledProv.ID,
		Label:      "key",
		Data:       map[string]any{"api_key": "sk-test-0123456789abcdef0123"},
	})
	if err != nil {
		t.Fatalf("add cred: %v", err)
	}
	if err := node.modelInfo.PutSnapshot(ctx, enabledProv.ID, []models.ModelInfo{{Name: "keep"}, {Name: "disabled-model"}, {Name: "unpicked"}}, util.Now()); err != nil {
		t.Fatalf("put snapshot: %v", err)
	}
	if err := node.modelInfo.SetOverride(ctx, models.ModelOverride{ProviderID: enabledProv.ID, Name: "disabled-model", Disabled: true}); err != nil {
		t.Fatalf("disable model override: %v", err)
	}
	if _, err := node.service.CreateShare(ctx, networkID, models.NetworkShareInput{
		ProviderID:    enabledProv.ID,
		AllModels:     false,
		Models:        []string{"keep", "disabled-model"},
		CredentialIDs: []string{cred.ID},
	}); err != nil {
		t.Fatalf("share active provider: %v", err)
	}

	offers, catalog, err := networkRuntime.buildOffers(ctx)
	if err != nil {
		t.Fatalf("buildOffers: %v", err)
	}
	if len(offers) != 1 || len(offers[0].Models) != 1 || offers[0].Models[0] != "keep" || len(catalog.Shares[offers[0].ShareID]) != 1 {
		t.Fatalf("offers=%+v catalog=%+v", offers, catalog)
	}

	// publishLocalState records recent dialers and skips expired ones, is idempotent, and skips when removed.
	networkRuntime.mutex.Lock()
	networkRuntime.inboundDialers["fresh-peer"] = time.Now()
	networkRuntime.inboundDialers["old-peer"] = time.Now().Add(-2 * dialerMemory)
	networkRuntime.mutex.Unlock()
	if err := networkRuntime.publishLocalState(ctx); err != nil {
		t.Fatalf("publishLocalState: %v", err)
	}
	state, ok := networkRuntime.stateOf(created.NodeID)
	if !ok || len(state.InboundDialers) != 1 || state.InboundDialers[0] != "fresh-peer" {
		t.Fatalf("InboundDialers = %+v", state.InboundDialers)
	}
	firstVersion := state.Version
	if err := networkRuntime.publishLocalState(ctx); err != nil {
		t.Fatalf("idempotent publishLocalState: %v", err)
	}
	if second, _ := networkRuntime.stateOf(created.NodeID); second.Version != firstVersion {
		t.Fatalf("unchanged publish bumped version from %d to %d", firstVersion, second.Version)
	}

	// A changed model list publishes a new catalog digest; the past
	// catalog goes with it.
	firstDigest := state.CatalogDigest
	if err := node.modelInfo.SetOverride(ctx, models.ModelOverride{ProviderID: enabledProv.ID, Name: "disabled-model"}); err != nil {
		t.Fatalf("enable model override: %v", err)
	}
	if err := networkRuntime.publishLocalState(ctx); err != nil {
		t.Fatalf("publish changed state: %v", err)
	}
	changed, _ := networkRuntime.stateOf(created.NodeID)
	if changed.CatalogDigest == firstDigest {
		t.Fatalf("catalog digest did not change: %s", firstDigest)
	}
	networkRuntime.mutex.RLock()
	_, keptOld := networkRuntime.catalogs[firstDigest]
	_, haveNew := networkRuntime.catalogs[changed.CatalogDigest]
	catalogCount := len(networkRuntime.catalogs)
	networkRuntime.mutex.RUnlock()
	if keptOld || !haveNew || catalogCount != 1 {
		t.Fatalf("catalogs: old kept=%v new held=%v count=%d, want only the new one", keptOld, haveNew, catalogCount)
	}

	// Removed runtime skips publishLocalState.
	networkRuntime.mutex.Lock()
	networkRuntime.removedBy = "remover"
	networkRuntime.mutex.Unlock()
	if err := networkRuntime.publishLocalState(ctx); err != nil {
		t.Fatalf("removed publishLocalState: %v", err)
	}
}
