package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"gorm.io/gorm"
)

func TestProviderVirtualDefaultOffKeepsOnlyUsedSwitches(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "virtual-default-off.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:14]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"used", "unused", "off"} {
		instance := providerInstanceSnapshot{ID: id, Name: id, TypeKey: "demo", CreatedAt: now, UpdatedAt: now}
		if err := gorm.G[providerInstanceSnapshot](primary).Create(ctx, &instance); err != nil {
			t.Fatalf("insert provider %s: %v", id, err)
		}
	}
	managed := func(id, providerID, slug string, disabled bool) virtualModelSnapshot {
		return virtualModelSnapshot{ID: id, Name: id, NameKey: id, ManagedProviderID: &providerID, ManagedEndpointSlug: &slug, Disabled: disabled, Version: 1, CreatedAt: now, UpdatedAt: now}
	}
	rows := []virtualModelSnapshot{
		managed("used-chat", "used", "chat", false),
		managed("used-speech", "used", "speech", true),
		managed("unused-chat", "unused", "chat", true),
		{ID: "custom", Name: "custom", NameKey: "custom", Disabled: true, Version: 1, CreatedAt: now, UpdatedAt: now},
	}
	if err := gorm.G[virtualModelSnapshot](primary).CreateInBatches(ctx, &rows, len(rows)); err != nil {
		t.Fatalf("insert virtual models: %v", err)
	}
	off := providerVirtualSettingSnapshot{ProviderID: "off", Disabled: true, EnabledEndpoints: []string{"chat"}, UpdatedAt: now}
	if err := gorm.G[providerVirtualSettingSnapshot](primary).Create(ctx, &off); err != nil {
		t.Fatalf("insert switched-off provider: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply provider virtual default off migration: %v", err)
	}

	settings, err := gorm.G[providerVirtualSwitchSnapshot](primary).Find(ctx)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if len(settings) != 1 || settings[0].ProviderID != "used" || !settings[0].Enabled || len(settings[0].DisabledEndpoints) != 0 {
		t.Fatalf("settings: got %+v, want one switched-on row for provider used", settings)
	}
	remaining, err := gorm.G[virtualModelSnapshot](primary).Find(ctx)
	if err != nil {
		t.Fatalf("read virtual models: %v", err)
	}
	kept := map[string]bool{}
	for _, row := range remaining {
		kept[row.ID] = true
	}
	for _, id := range []string{"used-chat", "used-speech", "custom"} {
		if !kept[id] {
			t.Errorf("virtual model %s was deleted", id)
		}
	}
	if kept["unused-chat"] {
		t.Error("the disabled managed model of a provider with none enabled survived")
	}
}
