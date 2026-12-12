package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm/clause"
)

func TestPooledNetworkRewritesNetworkModelReferences(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "pooled-network.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:21]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	providers := []providerInstanceSnapshot{
		{ID: "network:lab", Name: "Lab", TypeKey: "network", IsUIReadonly: true, Settings: map[string]any{"network_id": "n1"}, CreatedAt: now, UpdatedAt: now},
		{ID: "openai", Name: "OpenAI", TypeKey: "openai", CreatedAt: now, UpdatedAt: now},
	}
	if err := query.CreateInBatches(ctx, primary, &providers, len(providers)); err != nil {
		t.Fatalf("insert providers: %v", err)
	}
	token := routerTokenSnapshot{ID: "token", Name: "token", TokenHash: "hash", CreatedAt: now}
	if err := query.Create(ctx, primary, &token); err != nil {
		t.Fatalf("insert token: %v", err)
	}
	allowedProvider := tokenAllowedProviderSnapshot{TokenID: "token", ProviderID: "network:lab"}
	if err := query.Create(ctx, primary, &allowedProvider); err != nil {
		t.Fatalf("insert allowed provider: %v", err)
	}
	allowedModels := []tokenAllowedModelProviderSnapshot{
		{TokenID: "token", ModelID: "network:lab/kiro/glm-5", ProviderID: "network:lab"},
		{TokenID: "token", ModelID: "network:lab/openai/gpt-4o", ProviderID: "network:lab"},
		{TokenID: "token", ModelID: "openai/gpt-4o", ProviderID: "openai"},
		{TokenID: "token", ModelID: "network:lab/broken", ProviderID: "network:lab"},
	}
	if err := query.CreateInBatches(ctx, primary, &allowedModels, len(allowedModels)); err != nil {
		t.Fatalf("insert allowed models: %v", err)
	}
	virtual := virtualModelSnapshot{ID: "vm", Name: "Mix", NameKey: "mix", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &virtual); err != nil {
		t.Fatalf("insert virtual model: %v", err)
	}
	member := virtualModelMemberSnapshot{VirtualModelID: "vm", Position: 0, ProviderID: "network:lab", ModelName: "kiro/glm-5"}
	if err := query.Create(ctx, primary, &member); err != nil {
		t.Fatalf("insert member: %v", err)
	}
	override := modelOverrideSnapshot{ProviderID: "network:lab", ModelName: "kiro/glm-5", Disabled: true, DisplayName: "GLM"}
	if err := query.Create(ctx, primary, &override); err != nil {
		t.Fatalf("insert override: %v", err)
	}
	capability := modelOverrideCapabilitySnapshot{ProviderID: "network:lab", ModelName: "kiro/glm-5", Capability: "tools"}
	if err := query.Create(ctx, primary, &capability); err != nil {
		t.Fatalf("insert override capability: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase[:22]); err != nil {
		t.Fatalf("apply pooled network migration: %v", err)
	}

	if _, err := query.First[providerInstanceSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "network:lab"}); err == nil {
		t.Fatal("the network provider row survives")
	}
	backed, err := query.First[providerInstanceSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "kiro"})
	if err != nil || backed.TypeKey != "network" || !backed.IsUIReadonly || backed.Settings["models_auto_sync"] != false {
		t.Fatalf("network-backed kiro = %+v, err=%v", backed, err)
	}
	if local, err := query.First[providerInstanceSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "openai"}); err != nil || local.TypeKey != "openai" {
		t.Fatalf("local openai = %+v, err=%v, want it untouched", local, err)
	}
	models, err := query.Find[tokenAllowedModelProviderSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("read token models: %v", err)
	}
	got := map[string]string{}
	for _, row := range models {
		got[row.ModelID] = row.ProviderID
	}
	if len(got) != 2 || got["kiro/glm-5"] != "kiro" || got["openai/gpt-4o"] != "openai" {
		t.Fatalf("token models = %v, want kiro/glm-5 and openai/gpt-4o", got)
	}
	if providers, err := query.Find[tokenAllowedProviderSnapshot](ctx, primary); err != nil || len(providers) != 0 {
		t.Fatalf("token providers = %+v, err=%v, want the network rule dropped", providers, err)
	}
	members, err := query.Find[virtualModelMemberSnapshot](ctx, primary)
	if err != nil || len(members) != 1 || members[0].ProviderID != "kiro" || members[0].ModelName != "glm-5" {
		t.Fatalf("members = %+v, err=%v", members, err)
	}
	rewritten, err := query.First[modelOverrideSnapshot](ctx, primary, clause.Eq{Column: "provider_id", Value: "kiro"}, clause.Eq{Column: "model_name", Value: "glm-5"})
	if err != nil || !rewritten.Disabled || rewritten.DisplayName != "GLM" {
		t.Fatalf("override = %+v, err=%v", rewritten, err)
	}
	capabilities, err := query.Find[modelOverrideCapabilitySnapshot](ctx, primary, clause.Eq{Column: "provider_id", Value: "kiro"})
	if err != nil || len(capabilities) != 1 || capabilities[0].Capability != "tools" {
		t.Fatalf("override capabilities = %+v, err=%v", capabilities, err)
	}
}
