package blobstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStoreMemoryAndDiskSpill(t *testing.T) {
	dir := t.TempDir()
	// Plant an orphan temp file to verify startup cleanup.
	orphan := filepath.Join(dir, "blob-orphan")
	if err := os.WriteFile(orphan, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := New(Config{
		Dir:               dir,
		InlineMemoryBytes: 64,
		MaxMemoryBytes:    128,
		MaxDiskBytes:      1024,
		DefaultTTL:        time.Minute,
		ReapInterval:      time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected orphan removed, got %v", err)
	}

	scope := store.NewScope(nil)
	defer scope.Close()

	smallPayload := bytes.Repeat([]byte("a"), 32)
	small, err := scope.PutBytes(smallPayload, PutOptions{MIME: "text/plain", Filename: "small.txt"})
	if err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256(smallPayload)
	if small.SHA256() != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("sha256 mismatch: %s", small.SHA256())
	}
	if stats := store.Stats(); stats.TempFiles != 0 || stats.MemoryBytes != 32 {
		t.Fatalf("unexpected stats after small put: %+v", stats)
	}

	largePayload := bytes.Repeat([]byte("b"), 100)
	large, err := scope.PutBytes(largePayload, PutOptions{MIME: "application/octet-stream", Filename: "large.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if stats := store.Stats(); stats.TempFiles != 1 || stats.DiskBytes != 100 {
		t.Fatalf("unexpected stats after spill: %+v", stats)
	}

	// Open concurrently from two readers and verify Seek + full read.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reader, openErr := large.Open()
			if openErr != nil {
				t.Errorf("open: %v", openErr)
				return
			}
			defer reader.Close()
			first, readErr := io.ReadAll(reader)
			if readErr != nil || !bytes.Equal(first, largePayload) {
				t.Errorf("first read mismatch: err=%v len=%d", readErr, len(first))
				return
			}
			if _, seekErr := reader.Seek(0, io.SeekStart); seekErr != nil {
				t.Errorf("seek: %v", seekErr)
				return
			}
			second, readErr := io.ReadAll(reader)
			if readErr != nil || !bytes.Equal(second, largePayload) {
				t.Errorf("second read mismatch: err=%v len=%d", readErr, len(second))
			}
		}()
	}
	wg.Wait()

	// Exceeding MaxDiskBytes fails closed without leaking disk accounting.
	if _, err := scope.PutBytes(bytes.Repeat([]byte("c"), 1000), PutOptions{}); !errors.Is(err, ErrDiskLimit) {
		t.Fatalf("expected ErrDiskLimit, got %v", err)
	}
	if stats := store.Stats(); stats.DiskBytes != 100 || stats.TempFiles != 1 {
		t.Fatalf("disk accounting leaked after failure: %+v", stats)
	}

	// Release is idempotent and clears both RAM and temp file.
	scope.Close()
	scope.Close()
	if stats := store.Stats(); stats.Count != 0 || stats.MemoryBytes != 0 || stats.DiskBytes != 0 || stats.TempFiles != 0 {
		t.Fatalf("expected empty store after scope close, got %+v", stats)
	}
}

func TestStoreTTLDeferredRemovalAndDataURL(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store, err := New(Config{
		Dir:               t.TempDir(),
		InlineMemoryBytes: 8,
		DefaultTTL:        time.Minute,
		ReapInterval:      time.Hour,
		Now:               clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	scope := store.NewScope(nil)
	child := store.NewScope(scope)
	other := store.NewScope(nil)
	defer other.Close()

	raw := "hello world blob payload"
	dataURL := "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte(raw))
	blob, err := scope.PutDataURL(dataURL, PutOptions{Filename: "hello.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !child.Owns(blob) || other.Owns(blob) {
		t.Fatalf("unexpected ownership check: child=%v other=%v", child.Owns(blob), other.Owns(blob))
	}

	reader, err := blob.Open()
	if err != nil {
		t.Fatal(err)
	}
	// Advance past TTL and reap while reader is still open.
	advance(2 * time.Minute)
	if removed := store.ReapExpired(); removed != 0 {
		t.Fatalf("expected active reader to defer deletion, removed=%d", removed)
	}
	if stats := store.Stats(); stats.Count != 1 {
		t.Fatalf("blob vanished while reader open: %+v", stats)
	}
	// Reader still finishes reading its payload.
	got, err := io.ReadAll(reader)
	if err != nil || string(got) != raw {
		t.Fatalf("read after ttl: %q err=%v", string(got), err)
	}
	// Closing reader removes expired blob physically.
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if stats := store.Stats(); stats.Count != 0 || stats.TempFiles != 0 {
		t.Fatalf("expected expired blob deleted on reader close, got %+v", stats)
	}
}
