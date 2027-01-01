package modelinfo

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestModelChecksPersistenceAndCleanup(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	service := NewGorm(database, nil, nil, time.Hour)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	if err := service.SaveModelCheck(ctx, ModelCheckRecord{
		ProviderID: "p1", ModelName: "m1", CredentialID: "c1",
		OK: true, LatencyMs: 120, CheckedAt: now,
	}); err != nil {
		t.Fatalf("save c1 check: %v", err)
	}
	if err := service.SaveModelCheck(ctx, ModelCheckRecord{
		ProviderID: "p1", ModelName: "m1", CredentialID: "c2",
		OK: false, Code: "model_unavailable", Summary: "model unavailable", Error: "gone", CheckedAt: now,
	}); err != nil {
		t.Fatalf("save c2 check: %v", err)
	}
	if err := service.SaveModelCheck(ctx, ModelCheckRecord{
		ProviderID: "p2", ModelName: "m2", CredentialID: "",
		OK: true, LatencyMs: 80, CheckedAt: now,
	}); err != nil {
		t.Fatalf("save p2 check: %v", err)
	}

	// Upsert replaces the previous state for the same (provider, model, credential).
	if err := service.SaveModelCheck(ctx, ModelCheckRecord{
		ProviderID: "p1", ModelName: "m1", CredentialID: "c1",
		OK: false, Code: "quota_exceeded", Summary: "limited", CheckedAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("upsert c1 check: %v", err)
	}

	p1Checks, err := service.ListModelChecks(ctx, "p1")
	if err != nil {
		t.Fatalf("list p1 checks: %v", err)
	}
	if len(p1Checks) != 2 {
		t.Fatalf("got %d checks for p1, want 2: %+v", len(p1Checks), p1Checks)
	}

	if err := service.ForgetModelChecksForCredentials(ctx, []string{"c1"}); err != nil {
		t.Fatalf("forget credential check: %v", err)
	}
	p1Checks, err = service.ListModelChecks(ctx, "p1")
	if err != nil || len(p1Checks) != 1 || p1Checks[0].CredentialID != "c2" {
		t.Fatalf("checks after forget credential = %+v, err = %v", p1Checks, err)
	}

	if err := service.ForgetModelChecksForProvider(ctx, "p1"); err != nil {
		t.Fatalf("forget provider checks: %v", err)
	}
	p1Checks, err = service.ListModelChecks(ctx, "p1")
	if err != nil || len(p1Checks) != 0 {
		t.Fatalf("checks after forget provider = %+v, err = %v", p1Checks, err)
	}

	if err := service.ClearCache(ctx); err != nil {
		t.Fatalf("clear cache: %v", err)
	}
	allChecks, err := service.ListModelChecks(ctx, "")
	if err != nil || len(allChecks) != 0 {
		t.Fatalf("checks after clear cache = %+v, err = %v", allChecks, err)
	}
}
