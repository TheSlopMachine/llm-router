package proxypool

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"

	stdErrors "errors"
)

// TestBuiltinFreePoolSeedsOnNew pins the provider foreign-key target: every
// fresh service carries the built-in "auto" row, and custom listings stay
// free of it.
func TestBuiltinFreePoolSeedsOnNew(t *testing.T) {
	service, err := New(testutil.SetupTestSQLite(t))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	ctx := context.Background()
	pools, err := service.ListCustomPools(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pools) != 0 {
		t.Fatalf("custom pools must exclude the built-in free pool: %+v", pools)
	}
	if _, err := service.findCustomPool(ctx, BuiltinFreePoolID); err != nil {
		t.Fatalf("built-in free pool must resolve: %v", err)
	}
	if err := service.DeleteCustomPool(ctx, BuiltinFreePoolID); !stdErrors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("built-in delete must refuse with invalid input, got %v", err)
	}
}

// TestCustomPoolRoundTrip pins custom pool CRUD: save, name-ordered list,
// find by name, overwrite, and delete with not-found on missing.
func TestCustomPoolRoundTrip(t *testing.T) {
	service, err := New(testutil.SetupTestSQLite(t))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	ctx := context.Background()
	saved, err := service.SaveCustomPool(ctx, &models.CustomProxyPool{
		Name:    "Second",
		Entries: []models.ProxyEntry{{URL: "http://192.0.2.21:8080", Country: "de"}},
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.ID != "second" {
		t.Fatalf("slug id: got %q", saved.ID)
	}
	if _, err := service.SaveCustomPool(ctx, &models.CustomProxyPool{
		Name:    "First",
		Entries: []models.ProxyEntry{{URL: "http://192.0.2.22:8080"}},
	}); err != nil {
		t.Fatalf("save first: %v", err)
	}
	pools, err := service.ListCustomPools(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pools) != 2 || pools[0].Name != "First" || pools[1].Name != "Second" {
		t.Fatalf("name order: %+v", pools)
	}
	found, err := service.findCustomPool(ctx, "second")
	if err != nil || len(found.Entries) != 1 || found.Entries[0].Country != "DE" {
		t.Fatalf("find: %+v %v", found, err)
	}
	if err := service.DeleteCustomPool(ctx, "second"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := service.DeleteCustomPool(ctx, "second"); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("second delete must report not found, got %v", err)
	}
}

func TestDeleteCustomPoolDetachesReferencingProviders(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service, err := New(database)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	ctx := context.Background()
	if _, err := service.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "team",
		Name:    "Team",
		Entries: []models.ProxyEntry{{URL: "http://192.0.2.21:8080", Country: "US"}},
	}); err != nil {
		t.Fatalf("save team pool: %v", err)
	}
	now := time.Now().UTC()
	teamID := "team"
	autoID := BuiltinFreePoolID
	for _, row := range []record.ProviderInstance{
		{
			ID: "team-provider", Name: "Team Provider", TypeKey: "demo",
			ProxyPoolID: &teamID, ProxyCountries: []string{"US", "DE"},
			ProxyFallback: "direct", ProxyStickyTTLSeconds: 120,
			Settings: map[string]any{}, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "auto-provider", Name: "Auto Provider", TypeKey: "demo",
			ProxyPoolID: &autoID,
			Settings:    map[string]any{}, CreatedAt: now, UpdatedAt: now,
		},
	} {
		copyRow := row
		if err := query.Create(ctx, database.Handle, &copyRow); err != nil {
			t.Fatalf("seed provider %s: %v", row.ID, err)
		}
	}

	service.SetProviderProxyLookup(func(ctx context.Context, providerID string) (models.ProviderProxyConfig, error) {
		row, err := query.First[record.ProviderInstance](ctx, database.Handle, clause.Eq{Column: "id", Value: providerID})
		if err != nil {
			return models.ProviderProxyConfig{}, err
		}
		if row.ProxyPoolID == nil {
			return models.ProviderProxyConfig{}, nil
		}
		return models.ProviderProxyConfig{
			Pool:             *row.ProxyPoolID,
			Countries:        row.ProxyCountries,
			Fallback:         row.ProxyFallback,
			StickyTTLSeconds: row.ProxyStickyTTLSeconds,
		}, nil
	})
	var policyChanged int
	service.SetOnPolicyChanged(func() { policyChanged++ })

	// Warm the policy cache before deletion so invalidation is exercised.
	if policy, _, err := service.ResolvePolicy(ctx, "team-provider", ProxyRouteOverrides{}); err != nil || policy.Direct {
		t.Fatalf("warm team policy: policy=%+v err=%v", policy, err)
	}
	if err := service.DeleteCustomPool(ctx, BuiltinFreePoolID); !stdErrors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("built-in delete must still fail: %v", err)
	}
	if err := service.DeleteCustomPool(ctx, "team"); err != nil {
		t.Fatalf("delete referenced pool: %v", err)
	}
	if policyChanged != 1 {
		t.Fatalf("policy changed callbacks: got %d, want 1", policyChanged)
	}

	teamRow, err := query.First[record.ProviderInstance](ctx, database.Handle, clause.Eq{Column: "id", Value: "team-provider"})
	if err != nil {
		t.Fatalf("read team provider: %v", err)
	}
	if teamRow.ProxyPoolID != nil || len(teamRow.ProxyCountries) != 0 || teamRow.ProxyFallback != "" || teamRow.ProxyStickyTTLSeconds != 0 {
		t.Fatalf("team provider proxy fields not cleared: %+v", teamRow)
	}
	autoRow, err := query.First[record.ProviderInstance](ctx, database.Handle, clause.Eq{Column: "id", Value: "auto-provider"})
	if err != nil {
		t.Fatalf("read auto provider: %v", err)
	}
	if autoRow.ProxyPoolID == nil || *autoRow.ProxyPoolID != BuiltinFreePoolID {
		t.Fatalf("auto provider proxy pool changed: %+v", autoRow)
	}
	if policy, _, err := service.ResolvePolicy(ctx, "team-provider", ProxyRouteOverrides{}); err != nil || !policy.Direct {
		t.Fatalf("team policy after delete: policy=%+v err=%v", policy, err)
	}
}
