package dataset

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/klauspost/compress/zstd"

	"github.com/TheSlopMachine/llm-router/internal/db"
)

const snapshotPath = "snapshot/words.txt.zst"

func compress(t *testing.T, raw string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	encoder, err := zstd.NewWriter(&buffer, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := encoder.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func openDatabase(t *testing.T) *db.Database {
	t.Helper()
	directory := t.TempDir()
	database, err := db.OpenSQLite(context.Background(),
		filepath.Join(directory, "test.sqlite3"), filepath.Join(directory, "test.cache.sqlite3"), filepath.Join(directory, "test.events.sqlite3"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

// words is a service over a file of words that must start with "word".
func words(database *db.Database, snapshot fstest.MapFS) *Service[[]string] {
	return New(database, Definition[[]string]{
		Name: "words", Snapshot: snapshot, SnapshotPath: snapshotPath,
		Parse: func(body []byte) ([]string, error) {
			if !bytes.HasPrefix(body, []byte("word")) {
				return nil, errors.New("not a word list")
			}
			return strings.Fields(string(body)), nil
		},
		Count: func(words []string) int { return len(words) },
	})
}

func serve(t *testing.T, service *Service[[]string]) *atomic.Value {
	t.Helper()
	var body atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(body.Load().(string)))
	}))
	t.Cleanup(server.Close)
	service.definition.URL = server.URL
	service.client = server.Client()
	return &body
}

func TestLoadUsesSnapshotWithoutDownload(t *testing.T) {
	service := words(openDatabase(t), fstest.MapFS{snapshotPath: {Data: compress(t, "word one two")}})
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	status := service.Status()
	if status.Source != SourceSnapshot || status.Entries != 3 || status.Error != "" || status.DownloadedAt != nil {
		t.Fatalf("status = %+v, want the snapshot with 3 entries", status)
	}
}

func TestLoadWithoutSnapshotReportsIt(t *testing.T) {
	service := words(openDatabase(t), fstest.MapFS{"snapshot/.keep": {}})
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
	database := openDatabase(t)
	snapshot := fstest.MapFS{snapshotPath: {Data: compress(t, "word one two")}}
	service := words(database, snapshot)
	if err := service.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	body := serve(t, service)
	changes := 0
	service.OnChange(func(context.Context) { changes++ })
	for index, step := range []struct {
		body    string
		changes int
	}{{"word one two", 0}, {"word new", 1}, {"word new", 1}, {"word newer still", 2}} {
		body.Store(step.body)
		if err := service.Refresh(ctx); err != nil {
			t.Fatalf("refresh %d: %v", index, err)
		}
		if changes != step.changes {
			t.Fatalf("refresh %d: listeners ran %d times, want %d", index, changes, step.changes)
		}
	}
	if status := service.Status(); status.Source != SourceDownload || status.Entries != 3 || status.DownloadedAt == nil {
		t.Fatalf("status = %+v, want the download", status)
	}

	reopened := words(database, snapshot)
	if err := reopened.Load(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reopened.Current(); reopened.Status().Source != SourceDownload || strings.Join(got, " ") != "word newer still" {
		t.Fatalf("reload = %v from %s, want the stored download", got, reopened.Status().Source)
	}
}

func TestRefreshKeepsDataOnBadFile(t *testing.T) {
	ctx := context.Background()
	service := words(openDatabase(t), fstest.MapFS{snapshotPath: {Data: compress(t, "word one two")}})
	if err := service.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	serve(t, service).Store("<html>")
	if err := service.Refresh(ctx); err == nil {
		t.Fatal("refresh accepted a bad file")
	}
	status := service.Status()
	if status.Source != SourceSnapshot || status.Entries != 3 || status.Error == "" {
		t.Fatalf("status = %+v, want the snapshot kept with the error", status)
	}
	if wait := service.untilDue(); wait <= 0 || wait > retryInterval {
		t.Fatalf("next download in %s, want within the retry interval", wait)
	}
}
