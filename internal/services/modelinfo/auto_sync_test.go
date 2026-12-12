package modelinfo

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

type countingModelAdapter struct {
	*testutil.MockAdapter
	calls  atomic.Int32
	models []models.ModelInfo
}

func (a *countingModelAdapter) GetModelInfos(_ context.Context, _ *models.Credential, _ map[string]any) ([]models.ModelInfo, error) {
	a.calls.Add(1)
	copied := make([]models.ModelInfo, len(a.models))
	copy(copied, a.models)
	return copied, nil
}

func setupAutoSyncModelInfo(t *testing.T, cacheTTL time.Duration) (*GormService, *provider.GormService, *db.Database, *countingModelAdapter, string) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	adapter := &countingModelAdapter{
		MockAdapter: testutil.NewMockAdapter("counting"),
		models:      []models.ModelInfo{{Name: "model-v1", DisplayName: "Model V1"}},
	}
	providerService := provider.NewGorm(database)
	providerService.RegisterGoAdapter(adapter)
	instance, err := providerService.Create(ctx, provider.CreateOptions{Name: "Counting", TypeKey: "counting"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	service := NewGorm(database, providerService, credentialService, cacheTTL)
	return service, providerService, database, adapter, instance.ID
}

func TestAutoSyncOffSkipsExpiredMemoryCacheRefetch(t *testing.T) {
	service, providerService, _, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	initial, err := service.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("initial GetModelInfos: %v", err)
	}
	if len(initial) != 1 || initial[0].Name != "model-v1" || adapter.calls.Load() != 1 {
		t.Fatalf("initial = %+v, calls = %d", initial, adapter.calls.Load())
	}

	if _, err := providerService.Update(ctx, providerID, provider.UpdateOptions{
		Name:   "Counting",
		Config: map[string]any{provider.ModelsAutoSyncKey: false},
	}); err != nil {
		t.Fatalf("disable auto sync: %v", err)
	}

	// Expire the in-memory cache entry and change upstream catalog.
	service.mu.Lock()
	entry := service.cache[providerID]
	entry.expiresAt = util.Now().Add(-time.Minute)
	service.cache[providerID] = entry
	service.mu.Unlock()
	adapter.models = []models.ModelInfo{{Name: "model-v2", DisplayName: "Model V2"}}

	cached, err := service.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("GetModelInfos with auto sync off: %v", err)
	}
	if adapter.calls.Load() != 1 {
		t.Fatalf("expected zero upstream calls when auto sync off, got total %d", adapter.calls.Load())
	}
	if len(cached) != 1 || cached[0].Name != "model-v1" {
		t.Fatalf("expected retained model-v1, got %+v", cached)
	}
}

func TestAutoSyncOffHydratesExpiredSnapshotWithoutRefetch(t *testing.T) {
	service, providerService, database, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	staleTime := util.Now().Add(-2 * time.Hour)
	if err := service.PutSnapshot(ctx, providerID, []models.ModelInfo{{Name: "snapshot-model"}}, staleTime); err != nil {
		t.Fatalf("PutSnapshot: %v", err)
	}
	if _, err := providerService.Update(ctx, providerID, provider.UpdateOptions{
		Name:   "Counting",
		Config: map[string]any{provider.ModelsAutoSyncKey: false},
	}); err != nil {
		t.Fatalf("disable auto sync: %v", err)
	}

	// Simulate restart with empty in-memory cache.
	restarted := NewGorm(database, providerService, credential.NewGorm(database, providerService), time.Hour)
	adapter.models = []models.ModelInfo{{Name: "upstream-new"}}

	modelsList, err := restarted.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("restarted GetModelInfos: %v", err)
	}
	if adapter.calls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls after restart with auto sync off, got %d", adapter.calls.Load())
	}
	if len(modelsList) != 1 || modelsList[0].Name != "snapshot-model" {
		t.Fatalf("expected hydrated snapshot-model, got %+v", modelsList)
	}
}

func TestAutoSyncOnHydratesFreshSnapshotWithoutRefetch(t *testing.T) {
	service, providerService, database, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	if err := service.PutSnapshot(ctx, providerID, []models.ModelInfo{{Name: "fresh-snapshot"}}, util.Now()); err != nil {
		t.Fatalf("PutSnapshot: %v", err)
	}

	restarted := NewGorm(database, providerService, credential.NewGorm(database, providerService), time.Hour)
	adapter.models = []models.ModelInfo{{Name: "upstream-new"}}

	modelsList, err := restarted.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("restarted GetModelInfos: %v", err)
	}
	if adapter.calls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls for fresh snapshot, got %d", adapter.calls.Load())
	}
	if len(modelsList) != 1 || modelsList[0].Name != "fresh-snapshot" {
		t.Fatalf("expected fresh-snapshot, got %+v", modelsList)
	}
}

func TestAutoSyncOffMissingSnapshotReturnsEmptyAndKeepsCustomOverrides(t *testing.T) {
	service, providerService, _, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	if _, err := providerService.Update(ctx, providerID, provider.UpdateOptions{
		Name:   "Counting",
		Config: map[string]any{provider.ModelsAutoSyncKey: false},
	}); err != nil {
		t.Fatalf("disable auto sync: %v", err)
	}
	if err := service.SetOverride(ctx, models.ModelOverride{
		ProviderID: providerID,
		Name:       "custom-model",
		Custom:     true,
	}); err != nil {
		t.Fatalf("SetOverride: %v", err)
	}

	modelsList, err := service.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("GetModelInfos: %v", err)
	}
	if len(modelsList) != 0 || adapter.calls.Load() != 0 {
		t.Fatalf("expected empty list and 0 calls, got %+v (calls=%d)", modelsList, adapter.calls.Load())
	}

	views, err := service.MergedView(ctx, providerID)
	if err != nil {
		t.Fatalf("MergedView: %v", err)
	}
	if adapter.calls.Load() != 0 {
		t.Fatalf("expected 0 calls from MergedView, got %d", adapter.calls.Load())
	}
	if len(views) != 1 || views[0].Name != "custom-model" || !views[0].Custom {
		t.Fatalf("expected custom-model view, got %+v", views)
	}
}

func TestRefreshFetchesEvenWhenAutoSyncOff(t *testing.T) {
	service, providerService, _, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	if _, err := providerService.Update(ctx, providerID, provider.UpdateOptions{
		Name:   "Counting",
		Config: map[string]any{provider.ModelsAutoSyncKey: false},
	}); err != nil {
		t.Fatalf("disable auto sync: %v", err)
	}

	refreshed, err := service.Refresh(ctx, providerID)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if adapter.calls.Load() != 1 || len(refreshed) != 1 || refreshed[0].Name != "model-v1" {
		t.Fatalf("Refresh = %+v, calls = %d", refreshed, adapter.calls.Load())
	}

	adapter.models = []models.ModelInfo{{Name: "model-v2"}}
	refreshed, err = service.Refresh(ctx, providerID)
	if err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if adapter.calls.Load() != 2 || len(refreshed) != 2 {
		t.Fatalf("second Refresh = %+v, calls = %d", refreshed, adapter.calls.Load())
	}
}

func TestAutoSyncOnRefetchesAfterCacheExpiry(t *testing.T) {
	service, _, _, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	if _, err := service.GetModelInfos(ctx, providerID); err != nil {
		t.Fatalf("initial GetModelInfos: %v", err)
	}

	service.mu.Lock()
	entry := service.cache[providerID]
	entry.expiresAt = util.Now().Add(-time.Minute)
	service.cache[providerID] = entry
	service.mu.Unlock()
	adapter.models = []models.ModelInfo{{Name: "model-v2"}}

	refreshed, err := service.GetModelInfos(ctx, providerID)
	if err != nil {
		t.Fatalf("GetModelInfos after expiry: %v", err)
	}
	if adapter.calls.Load() != 2 || len(refreshed) != 2 {
		t.Fatalf("expected refetch on expiry when auto sync on, got %+v (calls=%d)", refreshed, adapter.calls.Load())
	}
}

func TestWarmMissingSkipsAutoSyncDisabled(t *testing.T) {
	service, providerService, _, adapter, providerID := setupAutoSyncModelInfo(t, time.Hour)
	ctx := context.Background()

	if _, err := providerService.Update(ctx, providerID, provider.UpdateOptions{
		Name:   "Counting",
		Config: map[string]any{provider.ModelsAutoSyncKey: false},
	}); err != nil {
		t.Fatalf("disable auto sync: %v", err)
	}

	service.WarmMissing(ctx)
	if adapter.calls.Load() != 0 {
		t.Fatalf("expected WarmMissing to skip auto-sync-disabled provider, got %d calls", adapter.calls.Load())
	}
}
