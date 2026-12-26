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

func TestDeduplicateVirtualMembersAfterPooledNetworkRewrite(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "dedup-pooled.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:21]); err != nil {
		t.Fatalf("apply migrations through v21: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	providers := []providerInstanceSnapshot{
		{ID: "network:lab", Name: "Lab", TypeKey: "network", IsUIReadonly: true, Settings: map[string]any{"network_id": "n1"}, CreatedAt: now, UpdatedAt: now},
		{ID: "openai", Name: "OpenAI", TypeKey: "openai", CreatedAt: now, UpdatedAt: now},
	}
	if err := query.CreateInBatches(ctx, primary, &providers, len(providers)); err != nil {
		t.Fatalf("seed providers: %v", err)
	}
	models := []virtualModelSnapshot{
		{ID: "mixed", Name: "Mixed", NameKey: "mixed", CreatedAt: now, UpdatedAt: now},
		{ID: "clean", Name: "Clean", NameKey: "clean", CreatedAt: now, UpdatedAt: now},
	}
	if err := query.CreateInBatches(ctx, primary, &models, len(models)); err != nil {
		t.Fatalf("seed virtual models: %v", err)
	}
	members := []virtualModelMemberSnapshot{
		{VirtualModelID: "mixed", Position: 0, ProviderID: "network:lab", ModelName: "openai/gpt-4o"},
		{VirtualModelID: "mixed", Position: 1, ProviderID: "network:lab", ModelName: "broken"},
		{VirtualModelID: "mixed", Position: 2, ProviderID: "openai", ModelName: "gpt-4o"},
		{VirtualModelID: "mixed", Position: 3, ProviderID: "network:lab", ModelName: "kiro/glm-5"},
		{VirtualModelID: "clean", Position: 0, ProviderID: "openai", ModelName: "gpt-4o"},
	}
	if err := query.CreateInBatches(ctx, primary, &members, len(members)); err != nil {
		t.Fatalf("seed virtual model members: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply remaining migrations: %v", err)
	}

	order := clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "position"}}}}
	gotMixed, err := query.Find[virtualModelMemberSnapshot](ctx, primary, clause.Eq{Column: "virtual_model_id", Value: "mixed"}, order)
	if err != nil {
		t.Fatalf("read mixed members: %v", err)
	}
	if len(gotMixed) != 2 ||
		gotMixed[0].Position != 0 || gotMixed[0].ProviderID != "openai" || gotMixed[0].ModelName != "gpt-4o" ||
		gotMixed[1].Position != 1 || gotMixed[1].ProviderID != "kiro" || gotMixed[1].ModelName != "glm-5" {
		t.Fatalf("mixed members = %+v, want [0:openai/gpt-4o, 1:kiro/glm-5]", gotMixed)
	}

	gotClean, err := query.Find[virtualModelMemberSnapshot](ctx, primary, clause.Eq{Column: "virtual_model_id", Value: "clean"}, order)
	if err != nil {
		t.Fatalf("read clean members: %v", err)
	}
	if len(gotClean) != 1 || gotClean[0].Position != 0 || gotClean[0].ProviderID != "openai" || gotClean[0].ModelName != "gpt-4o" {
		t.Fatalf("clean members = %+v, want [0:openai/gpt-4o]", gotClean)
	}
}

func TestDeduplicateVirtualMembersCompactsExistingDuplicates(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "dedup-existing.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:30]); err != nil {
		t.Fatalf("apply migrations through v30: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	provider := providerInstanceSnapshot{ID: "openai", Name: "OpenAI", TypeKey: "openai", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &provider); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	model := virtualModelSnapshot{ID: "dup", Name: "Dup", NameKey: "dup", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &model); err != nil {
		t.Fatalf("seed virtual model: %v", err)
	}
	members := []virtualModelMemberSnapshot{
		{VirtualModelID: "dup", Position: 0, ProviderID: "openai", ModelName: "gpt-4o"},
		{VirtualModelID: "dup", Position: 2, ProviderID: "openai", ModelName: "gpt-4o"},
		{VirtualModelID: "dup", Position: 5, ProviderID: "openai", ModelName: "gpt-4o-mini"},
	}
	if err := query.CreateInBatches(ctx, primary, &members, len(members)); err != nil {
		t.Fatalf("seed duplicate members: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply v31 migration: %v", err)
	}

	order := clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "position"}}}}
	got, err := query.Find[virtualModelMemberSnapshot](ctx, primary, clause.Eq{Column: "virtual_model_id", Value: "dup"}, order)
	if err != nil {
		t.Fatalf("read deduplicated members: %v", err)
	}
	if len(got) != 2 ||
		got[0].Position != 0 || got[0].ModelName != "gpt-4o" ||
		got[1].Position != 1 || got[1].ModelName != "gpt-4o-mini" {
		t.Fatalf("deduplicated members = %+v, want [0:gpt-4o, 1:gpt-4o-mini]", got)
	}
}
