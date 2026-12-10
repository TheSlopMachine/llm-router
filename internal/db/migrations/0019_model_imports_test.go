package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestModelImportsSeedFromCachedModels(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "model-imports.cache.sqlite3"))
	if err := migrate.Run(ctx, cache, RegistryCache[:2]); err != nil {
		t.Fatalf("apply earlier cache migrations: %v", err)
	}
	snapshot := cacheModelInfoSnapshot{ProviderID: "groq", CachedAt: time.Now().UTC()}
	if err := query.Create(ctx, cache, &snapshot); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}
	for _, name := range []string{"llama", "whisper"} {
		row := cacheModelInfo{ProviderID: "groq", ModelName: name}
		if err := query.Create(ctx, cache, &row); err != nil {
			t.Fatalf("insert model %s: %v", name, err)
		}
	}

	if err := migrate.Run(ctx, cache, RegistryCache); err != nil {
		t.Fatalf("apply model imports migration: %v", err)
	}

	rows, err := query.Find[cacheModelImport](ctx, cache)
	if err != nil {
		t.Fatalf("read model imports: %v", err)
	}
	imported := map[string]bool{}
	for _, row := range rows {
		imported[row.ProviderID+"/"+row.ModelName] = true
	}
	if len(imported) != 2 || !imported["groq/llama"] || !imported["groq/whisper"] {
		t.Fatalf("model imports: got %v, want groq/llama and groq/whisper", imported)
	}
}
