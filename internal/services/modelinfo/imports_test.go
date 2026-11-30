package modelinfo

import (
	"testing"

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
