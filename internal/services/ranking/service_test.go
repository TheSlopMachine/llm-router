package ranking

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/klauspost/compress/zstd"

	"github.com/TheSlopMachine/llm-router/internal/db"
)

func compressFixture(t *testing.T, raw string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	encoder, err := zstd.NewWriter(&buffer, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("new zstd encoder: %v", err)
	}
	if _, err := encoder.Write([]byte(raw)); err != nil {
		t.Fatalf("encode zstd fixture: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close zstd encoder: %v", err)
	}
	return buffer.Bytes()
}

func openService(t *testing.T, snapshot fstest.MapFS) (*Service, *db.Database) {
	t.Helper()
	directory := t.TempDir()
	database, err := db.OpenSQLite(
		context.Background(),
		filepath.Join(directory, "test.sqlite3"),
		filepath.Join(directory, "test.cache.sqlite3"),
		filepath.Join(directory, "test.events.sqlite3"),
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	service := New(database)
	service.snapshot = snapshot
	return service, database
}

func serveRanking(t *testing.T, service *Service, body *string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(*body))
	}))
	t.Cleanup(server.Close)
	service.url = server.URL
	service.client = server.Client()
}

func TestLoadUsesSnapshotWithoutDownload(t *testing.T) {
	service, _ := openService(t, fstest.MapFS{snapshotPath: {Data: compressFixture(t, fixture)}})
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	status := service.Status()
	if status.Source != SourceSnapshot || status.Models != 7 || status.Error != "" {
		t.Fatalf("status = %+v, want snapshot with 7 models", status)
	}
	if rank, ok := service.Current().Rank("gpt-4o"); !ok || rank != 7 {
		t.Fatalf("rank = %d, %v, want 7", rank, ok)
	}
}

func TestLoadWithoutSnapshotReportsIt(t *testing.T) {
	service, _ := openService(t, fstest.MapFS{"snapshot/.keep": {}})
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	status := service.Status()
	if status.Source != SourceNone || status.Error == "" || service.Current() != nil {
		t.Fatalf("status = %+v, want none with an error", status)
	}
}

func TestRefreshStoresDownloadAndNotifiesOnChange(t *testing.T) {
	ctx := context.Background()
	compressed := compressFixture(t, fixture)
	service, database := openService(t, fstest.MapFS{snapshotPath: {Data: compressed}})
	if err := service.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	body := "rank,id,name,openrouter_id,hf_id\n1,gpt-4o,GPT-4o,openai/gpt-4o,\n"
	serveRanking(t, service, &body)
	changes := 0
	service.OnChange(func(context.Context) { changes++ })
	if err := service.Refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := service.Refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if changes != 1 {
		t.Fatalf("listeners ran %d times, want once for one change", changes)
	}
	status := service.Status()
	if status.Source != SourceDownload || status.Models != 1 || status.DownloadedAt == nil {
		t.Fatalf("status = %+v, want the download", status)
	}

	reopened := New(database)
	reopened.snapshot = fstest.MapFS{snapshotPath: {Data: compressed}}
	if err := reopened.Load(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reopened.Status().Source != SourceDownload {
		t.Fatalf("reload source = %s, want the stored download", reopened.Status().Source)
	}
}

func TestRefreshKeepsRankingOnBadFile(t *testing.T) {
	ctx := context.Background()
	service, _ := openService(t, fstest.MapFS{snapshotPath: {Data: compressFixture(t, fixture)}})
	if err := service.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	body := "<html>not a ranking</html>"
	serveRanking(t, service, &body)
	if err := service.Refresh(ctx); err == nil {
		t.Fatal("refresh accepted a bad file")
	}
	status := service.Status()
	if status.Source != SourceSnapshot || status.Models != 7 || status.Error == "" {
		t.Fatalf("status = %+v, want the snapshot kept with the error", status)
	}
}

func TestEmbeddedSnapshotHasNoLegacyCSVAndLoads(t *testing.T) {
	entries, err := fs.ReadDir(snapshotFiles, "snapshot")
	if err != nil {
		t.Fatalf("read embedded snapshot dir: %v", err)
	}
	hasZst := false
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".csv") {
			t.Fatalf("unexpected legacy uncompressed snapshot %q embedded", entry.Name())
		}
		if entry.Name() == "models.csv.zst" {
			hasZst = true
		}
	}
	if !hasZst {
		return
	}
	directory := t.TempDir()
	database, err := db.OpenSQLite(
		context.Background(),
		filepath.Join(directory, "test.sqlite3"),
		filepath.Join(directory, "test.cache.sqlite3"),
		filepath.Join(directory, "test.events.sqlite3"),
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer database.Close()
	service := New(database)
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load embedded snapshot: %v", err)
	}
	status := service.Status()
	if status.Source != SourceSnapshot || status.Models == 0 {
		t.Fatalf("embedded snapshot status = %+v, want non-empty snapshot", status)
	}
}
