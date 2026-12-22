package ranking

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
)

func TestEmbeddedSnapshotLoads(t *testing.T) {
	directory := t.TempDir()
	database, err := db.OpenSQLite(context.Background(),
		filepath.Join(directory, "test.sqlite3"), filepath.Join(directory, "test.cache.sqlite3"), filepath.Join(directory, "test.events.sqlite3"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	service := New(database)
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	status := service.Status()
	if status.Source == dataset.SourceNone {
		t.Skip("the build has no snapshot: run make init")
	}
	if service.Current().Models() == 0 || status.Entries != service.Current().Models() {
		t.Fatalf("status = %+v, want ranked models", status)
	}
}

func TestNilServiceHasNoRanking(t *testing.T) {
	var service *Service
	if service.Current() != nil {
		t.Fatal("a nil service has a ranking")
	}
}
