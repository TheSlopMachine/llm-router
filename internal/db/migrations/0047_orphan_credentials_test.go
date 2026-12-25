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

func TestOrphanCredentialsMigrationPreservesRowsAndDropsProviderCascade(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "orphan.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:29]); err != nil {
		t.Fatalf("migrate through v29: %v", err)
	}
	now := time.Now().UTC()
	provider := providerInstanceSnapshot{ID: "demo", Name: "Demo", TypeKey: "demo", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &provider); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	raw := "llmr-enc:v1:opaque"
	cred := orphanCredentialReadSnapshot{ID: "cred-1", ProviderID: "demo", Label: "Primary", Data: &raw, StatusJSON: `{"ok":true}`, Billing: "metered", MigratedVersion: "1.0.0", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &cred); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	tok := routerTokenSnapshot{ID: "tok-1", Name: "Tok", TokenHash: "hash", CreatedAt: now}
	if err := query.Create(ctx, primary, &tok); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	if err := query.Create(ctx, primary, &orphanTokenAllowedCredentialRow{TokenID: "tok-1", CredentialID: "cred-1"}); err != nil {
		t.Fatalf("seed allowed credential: %v", err)
	}
	scope := tokenCredentialScopeSnapshot{ID: "scope-1", TokenID: "tok-1", ProviderID: "demo"}
	if err := query.Create(ctx, primary, &scope); err != nil {
		t.Fatalf("seed token scope: %v", err)
	}
	if err := query.Create(ctx, primary, &orphanTokenScopeCredentialRow{ScopeID: "scope-1", CredentialID: "cred-1"}); err != nil {
		t.Fatalf("seed scope credential: %v", err)
	}
	net := networkSnapshot{ID: "net-1", Name: "Net", Slug: "net", NodeID: "node-1", NodeName: "Node", PrivateKey: "k", PublicAddress: "https://example.test", JoinedAt: now}
	if err := query.Create(ctx, primary, &net); err != nil {
		t.Fatalf("seed network: %v", err)
	}
	share := networkShareSnapshot{ID: "share-1", NetworkID: "net-1", ProviderID: "demo", CreatedAt: now}
	if err := query.Create(ctx, primary, &share); err != nil {
		t.Fatalf("seed share: %v", err)
	}
	if err := query.Create(ctx, primary, &orphanNetworkShareCredentialRow{ShareID: "share-1", CredentialID: "cred-1"}); err != nil {
		t.Fatalf("seed share credential: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("migrate through v30: %v", err)
	}

	got, err := query.First[orphanCredentialReadSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "cred-1"})
	if err != nil {
		t.Fatalf("read migrated credential: %v", err)
	}
	if got.Label != "Primary" || got.Data == nil || *got.Data != raw || got.Billing != "metered" || got.MigratedVersion != "1.0.0" {
		t.Fatalf("migrated credential mutated: %+v", got)
	}
	if count, err := query.Count[orphanTokenAllowedCredentialRow](ctx, primary); err != nil || count != 1 {
		t.Fatalf("allowed credentials = %d (%v), want 1", count, err)
	}
	if count, err := query.Count[orphanTokenScopeCredentialRow](ctx, primary); err != nil || count != 1 {
		t.Fatalf("scope credentials = %d (%v), want 1", count, err)
	}
	if count, err := query.Count[orphanNetworkShareCredentialRow](ctx, primary); err != nil || count != 1 {
		t.Fatalf("share credentials = %d (%v), want 1", count, err)
	}

	// Deleting the provider must leave the credential behind as an orphan.
	if _, err := query.Delete[providerInstanceSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "demo"}); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if count, err := query.Count[orphanCredentialReadSnapshot](ctx, primary); err != nil || count != 1 {
		t.Fatalf("credentials after provider delete = %d (%v), want 1", count, err)
	}
	// Deleting the credential must still cascade to child tables.
	if _, err := query.Delete[orphanCredentialReadSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "cred-1"}); err != nil {
		t.Fatalf("delete credential: %v", err)
	}
	if count, err := query.Count[orphanTokenAllowedCredentialRow](ctx, primary); err != nil || count != 0 {
		t.Fatalf("allowed credentials after credential delete = %d (%v), want 0", count, err)
	}
}
