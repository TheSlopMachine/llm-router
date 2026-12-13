package modelinfo

import (
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestDisableModelKeepsOverrideFields(t *testing.T) {
	service, ctx, database := setupGormModelInfo(t)
	seedGormProvider(t, database, ctx, "modelinfo-test", "Test")
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "modelinfo-test", Name: "named", DisplayName: "Named", InputModalities: []string{"text"}}); err != nil {
		t.Fatalf("set override: %v", err)
	}

	for _, name := range []string{"named", "bare"} {
		if err := service.DisableModel(ctx, "modelinfo-test", name); err != nil {
			t.Fatalf("disable %s: %v", name, err)
		}
		if enabled, err := service.IsModelEnabled(ctx, "modelinfo-test", name); err != nil || enabled {
			t.Fatalf("model %s stays enabled (err %v)", name, err)
		}
	}
	override, err := service.GetOverride(ctx, "modelinfo-test", "named")
	if err != nil {
		t.Fatalf("get override: %v", err)
	}
	if override.DisplayName != "Named" || len(override.InputModalities) != 1 {
		t.Fatalf("override lost its fields: %+v", override)
	}
}

func TestRecordImportsAddsNames(t *testing.T) {
	service, ctx, _ := setupGormModelInfo(t)

	if err := service.RecordImports(ctx, "groq", []string{"llama", "whisper"}); err != nil {
		t.Fatalf("record imports: %v", err)
	}
	if err := service.RecordImports(ctx, "groq", []string{"llama", "gemma"}); err != nil {
		t.Fatalf("record imports again: %v", err)
	}
	imported, err := service.ImportedModels(ctx, "groq")
	if err != nil {
		t.Fatalf("imported models: %v", err)
	}
	if len(imported) != 3 || !imported["llama"] || !imported["whisper"] || !imported["gemma"] {
		t.Fatalf("imported = %v, want llama, whisper and gemma", imported)
	}
	if err := service.InvalidateProvider(ctx, "groq"); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	if imported, _ := service.ImportedModels(ctx, "groq"); len(imported) != 3 {
		t.Fatalf("invalidation cleared imports: %v", imported)
	}
}

func TestModelRecheckLifecycleAndCleanup(t *testing.T) {
	service, ctx, database := setupGormModelInfo(t)
	seedGormProvider(t, database, ctx, "groq", "Groq")
	now := time.Now().UTC()

	// Upsert keeps a single row per (provider, model).
	if err := service.ScheduleModelRecheck(ctx, "groq", "llama", "chat", "unknown", now.Add(-time.Minute)); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if err := service.ScheduleModelRecheck(ctx, "groq", "llama", "chat", "quota_exceeded", now.Add(-time.Second)); err != nil {
		t.Fatalf("reschedule via upsert: %v", err)
	}
	due, err := service.DueModelRechecks(ctx, now, 10)
	if err != nil || len(due) != 1 || due[0].LastCode != "quota_exceeded" {
		t.Fatalf("due = %+v (err %v), want single upserted row", due, err)
	}

	// CAS reschedule advances when updated_at matches.
	if err := service.RescheduleModelRecheck(ctx, "groq", "llama", "chat", "unknown", due[0].UpdatedAt, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("reschedule CAS: %v", err)
	}
	if futureDue, _ := service.DueModelRechecks(ctx, now, 10); len(futureDue) != 0 {
		t.Fatalf("expected no due rows after advancing, got %+v", futureDue)
	}

	// Clearing removes the row and a stale CAS reschedule does not resurrect it.
	if err := service.ClearModelRecheck(ctx, "groq", "llama"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if err := service.RescheduleModelRecheck(ctx, "groq", "llama", "chat", "unknown", due[0].UpdatedAt, now.Add(-time.Second)); err != nil {
		t.Fatalf("stale reschedule CAS: %v", err)
	}
	if afterClear, _ := service.DueModelRechecks(ctx, now.Add(48*time.Hour), 10); len(afterClear) != 0 {
		t.Fatalf("stale CAS resurrected cleared row: %+v", afterClear)
	}

	// DisableModel and SetOverride(Disabled: true) clear pending rechecks.
	if err := service.ScheduleModelRecheck(ctx, "groq", "a", "chat", "unknown", now.Add(-time.Second)); err != nil {
		t.Fatalf("schedule a: %v", err)
	}
	if err := service.DisableModel(ctx, "groq", "a"); err != nil {
		t.Fatalf("disable a: %v", err)
	}
	if err := service.ScheduleModelRecheck(ctx, "groq", "b", "chat", "unknown", now.Add(-time.Second)); err != nil {
		t.Fatalf("schedule b: %v", err)
	}
	if err := service.SetOverride(ctx, models.ModelOverride{ProviderID: "groq", Name: "b", Disabled: true}); err != nil {
		t.Fatalf("override disable b: %v", err)
	}
	if remaining, _ := service.DueModelRechecks(ctx, now, 10); len(remaining) != 0 {
		t.Fatalf("disabling models did not clear rechecks: %+v", remaining)
	}
}
