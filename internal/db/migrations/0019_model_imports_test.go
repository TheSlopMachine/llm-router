package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"gorm.io/gorm"
)

func TestModelImportsSeedFromCachedModels(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "model-imports.cache.sqlite3"))
	if err := migrate.Run(ctx, cache, RegistryCache[:2]); err != nil {
		t.Fatalf("apply earlier cache migrations: %v", err)
	}
	snapshot := cacheModelInfoSnapshot{ProviderID: "groq", CachedAt: time.Now().UTC()}
	if err := gorm.G[cacheModelInfoSnapshot](cache).Create(ctx, &snapshot); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}
	for _, name := range []string{"llama", "whisper"} {
		row := cacheModelInfo{ProviderID: "groq", ModelName: name}
		if err := gorm.G[cacheModelInfo](cache).Create(ctx, &row); err != nil {
			t.Fatalf("insert model %s: %v", name, err)
		}
	}

	if err := migrate.Run(ctx, cache, RegistryCache); err != nil {
		t.Fatalf("apply model imports migration: %v", err)
	}

	rows, err := gorm.G[cacheModelImport](cache).Find(ctx)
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
