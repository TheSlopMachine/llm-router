package datamanagement

import (
	"context"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestBackupPreservesHiddenModels(t *testing.T) {
	source := newDataStack(t)
	ctx := context.Background()

	customProvider, _ := installCustomProvider(t, source, "acme")
	if err := source.modelInfo.SetOverride(ctx, models.ModelOverride{
		ProviderID: customProvider.ID,
		Name:       "gpt-4o",
		Hidden:     true,
	}); err != nil {
		t.Fatalf("set hidden override: %v", err)
	}
	createdVM := &models.VirtualModel{
		Name:   "hidden-vm",
		Hidden: true,
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(customProvider.ID + "/gpt-4o")}},
	}
	if err := source.virtuals.Create(ctx, createdVM); err != nil {
		t.Fatalf("create hidden virtual model: %v", err)
	}

	archive, _, err := source.service.Export(ctx, ExportOptions{Secrets: SecretsPlain})
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target := newDataStack(t)
	result, err := target.service.Import(ctx, archive, "", ImportOptions{Mode: ImportMerge})
	if err != nil || result.Failure != nil {
		t.Fatalf("import: err=%v failure=%+v", err, result.Failure)
	}
	override, err := target.modelInfo.GetOverride(ctx, customProvider.ID, "gpt-4o")
	if err != nil || !override.Hidden {
		t.Fatalf("imported override hidden = %+v, err=%v", override, err)
	}
	importedVM, err := target.virtuals.Get(ctx, createdVM.ID)
	if err != nil || !importedVM.Hidden {
		t.Fatalf("imported virtual model hidden = %+v, err=%v", importedVM, err)
	}
}
