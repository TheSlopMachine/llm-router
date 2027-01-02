package modelinfo

import (
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestModelOverrides_EnableDisable(t *testing.T) {
	service, ctx, database := setupGormModelInfo(t)
	seedGormProvider(t, database, ctx, "modelinfo-test", "Test")

	if enabled, err := service.IsModelEnabled(ctx, "modelinfo-test", "live-model"); err != nil || !enabled {
		t.Fatal("models are enabled by default")
	}
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "live-model", Disabled: true}); err != nil {
		t.Fatalf("set override: %v", err)
	}
	if enabled, err := service.IsModelEnabled(ctx, "modelinfo-test", "live-model"); err != nil || enabled {
		t.Fatal("override did not disable the model")
	}
	if err := service.DeleteOverride(ctx, "modelinfo-test", "live-model"); err != nil {
		t.Fatalf("delete override: %v", err)
	}
	if enabled, err := service.IsModelEnabled(ctx, "modelinfo-test", "live-model"); err != nil || !enabled {
		t.Fatal("model stays disabled after override removal")
	}
}

func TestModelOverrides_MergedView(t *testing.T) {
	service, ctx, database := setupGormModelInfo(t)
	seedGormProvider(t, database, ctx, "modelinfo-test", "Test")

	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "mock-model", Disabled: true, Capabilities: []string{"tools"}}); err != nil {
		t.Fatalf("disable override: %v", err)
	}
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "hand-added", Custom: true, DisplayName: "Hand Added", Capabilities: []string{"vision"}}); err != nil {
		t.Fatalf("custom override: %v", err)
	}

	views, err := service.MergedView(ctx, "modelinfo-test")
	if err != nil {
		t.Fatalf("merged view: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("expected 2 models (live + custom), got %d", len(views))
	}
	var live, custom *ModelView
	for i := range views {
		switch views[i].Name {
		case "mock-model":
			live = &views[i]
		case "hand-added":
			custom = &views[i]
		}
	}
	if live == nil || custom == nil {
		t.Fatalf("missing models in view: %v", views)
	}
	if !live.Disabled || live.Custom {
		t.Errorf("live-model flags: %+v", live)
	}
	if len(live.Capabilities) != 1 || live.Capabilities[0] != "tools" {
		t.Errorf("live-model capabilities: %v", live.Capabilities)
	}
	if !custom.Custom || custom.Disabled || custom.DisplayName != "Hand Added" {
		t.Errorf("hand-added flags: %+v", custom)
	}
}

func TestViewsNameThePriceSource(t *testing.T) {
	service, _, _ := setupGormModelInfo(t)
	stated, listed := 1.0, 2.0
	views := []ModelView{
		{ModelInfo: models.ModelInfo{Name: "stated", Pricing: &models.ModelPricing{Currency: "CNY", Input: &stated}}},
		{ModelInfo: models.ModelInfo{Name: "listed"}},
		{ModelInfo: models.ModelInfo{Name: "unknown"}},
	}
	service.SetPriceCatalog(func(modelName string) *models.ModelPricing {
		if modelName == "unknown" {
			return nil
		}
		return &models.ModelPricing{Currency: "USD", Input: &listed}
	})
	service.priceViews(views)
	if views[0].PriceSource != PriceSourceProvider || *views[0].Pricing.Input != stated {
		t.Errorf("the price of the provider must win: %+v", views[0])
	}
	if views[1].PriceSource != PriceSourceCatalog || views[1].Pricing == nil || *views[1].Pricing.Input != listed {
		t.Errorf("the catalog must fill a missing price: %+v", views[1])
	}
	if views[2].PriceSource != "" || views[2].Pricing != nil {
		t.Errorf("an unknown model has no price: %+v", views[2])
	}
}

func TestModelOverrides_Validation(t *testing.T) {
	service, ctx, _ := setupGormModelInfo(t)
	if err := service.SetOverride(ctx, models.ModelOverride{Name: "x"}); err == nil {
		t.Error("expected error for missing provider id")
	}
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "p"}); err == nil {
		t.Error("expected error for missing model name")
	}
}

func TestModelOverrides_Hidden(t *testing.T) {
	service, ctx, database := setupGormModelInfo(t)
	seedGormProvider(t, database, ctx, "modelinfo-test", "Test")

	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "mock-model", Hidden: true}); err != nil {
		t.Fatalf("set hidden override: %v", err)
	}
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "custom-hidden", Custom: true, Hidden: true}); err != nil {
		t.Fatalf("set custom hidden override: %v", err)
	}
	if enabled, err := service.IsModelEnabled(ctx, "modelinfo-test", "mock-model"); err != nil || !enabled {
		t.Fatalf("hidden model must remain enabled: enabled=%v err=%v", enabled, err)
	}
	views, err := service.MergedView(ctx, "modelinfo-test")
	if err != nil {
		t.Fatalf("merged view: %v", err)
	}
	found := map[string]ModelView{}
	for _, view := range views {
		found[view.Name] = view
	}
	if !found["mock-model"].Hidden || found["mock-model"].Disabled {
		t.Fatalf("unexpected live model flags: %+v", found["mock-model"])
	}
	if !found["custom-hidden"].Hidden || !found["custom-hidden"].Custom || found["custom-hidden"].Disabled {
		t.Fatalf("unexpected custom model flags: %+v", found["custom-hidden"])
	}

	if err := service.DisableModel(ctx, "modelinfo-test", "mock-model"); err != nil {
		t.Fatalf("disable model: %v", err)
	}
	override, err := service.GetOverride(ctx, "modelinfo-test", "mock-model")
	if err != nil {
		t.Fatalf("get override: %v", err)
	}
	if !override.Disabled || !override.Hidden {
		t.Fatalf("DisableModel must preserve Hidden: %+v", override)
	}
}
