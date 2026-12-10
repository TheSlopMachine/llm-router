package shared

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func decodeZstdTest(t *testing.T, compressed []byte) []byte {
	t.Helper()
	decoder, err := zstd.NewReader(bytes.NewReader(compressed), zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatalf("new zstd decoder: %v", err)
	}
	defer decoder.Close()
	decompressed, err := io.ReadAll(decoder)
	if err != nil {
		t.Fatalf("read zstd payload: %v", err)
	}
	return decompressed
}

func readTarZstdTest(t *testing.T, archivePath string) map[string][]byte {
	t.Helper()
	compressed, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read %s: %v", archivePath, err)
	}
	decompressed := decodeZstdTest(t, compressed)
	tarReader := tar.NewReader(bytes.NewReader(decompressed))
	entries := make(map[string][]byte)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read tar entry: %v", err)
		}
		content, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatalf("read tar body %s: %v", header.Name, err)
		}
		entries[header.Name] = content
	}
	return entries
}

func TestCompressZstdDeterminism(t *testing.T) {
	payload := []byte(strings.Repeat("veritas-ranking-row,gpt-4o,openai/gpt-4o\n", 100))
	first, err := CompressZstd(payload)
	if err != nil {
		t.Fatalf("first CompressZstd: %v", err)
	}
	second, err := CompressZstd(payload)
	if err != nil {
		t.Fatalf("second CompressZstd: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("CompressZstd output is not deterministic")
	}
	if !bytes.Equal(decodeZstdTest(t, first), payload) {
		t.Fatal("CompressZstd round-trip mismatch")
	}
}

func TestCompressFileZstd(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, "payload.bin")
	destination := filepath.Join(directory, "nested", "payload.bin.zst")
	content := []byte(strings.Repeat("gateway-binary-bytes-", 200))
	if err := os.WriteFile(source, content, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := CompressFileZstd(source, destination); err != nil {
		t.Fatalf("CompressFileZstd: %v", err)
	}
	compressed, err := os.ReadFile(destination)
	if err != nil {
		t.Fatalf("read destination: %v", err)
	}
	if !bytes.Equal(decodeZstdTest(t, compressed), content) {
		t.Fatal("CompressFileZstd round-trip mismatch")
	}
}

func TestPackDirectoryTarZstdAndPackFilesTarZstd(t *testing.T) {
	sourceDirectory := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(filepath.Join(sourceDirectory, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	indexHTML := []byte("<!doctype html><html></html>")
	scriptJS := []byte("console.log('hello');")
	if err := os.WriteFile(filepath.Join(sourceDirectory, "index.html"), indexHTML, 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sourceDirectory, "assets", "app.js"), scriptJS, 0o644); err != nil {
		t.Fatalf("write app.js: %v", err)
	}

	firstArchive := filepath.Join(t.TempDir(), "first.tar.zst")
	secondArchive := filepath.Join(t.TempDir(), "second.tar.zst")
	if err := PackDirectoryTarZstd(sourceDirectory, firstArchive); err != nil {
		t.Fatalf("first PackDirectoryTarZstd: %v", err)
	}
	if err := PackDirectoryTarZstd(sourceDirectory, secondArchive); err != nil {
		t.Fatalf("second PackDirectoryTarZstd: %v", err)
	}

	firstBytes, err := os.ReadFile(firstArchive)
	if err != nil {
		t.Fatalf("read first archive: %v", err)
	}
	secondBytes, err := os.ReadFile(secondArchive)
	if err != nil {
		t.Fatalf("read second archive: %v", err)
	}
	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatal("PackDirectoryTarZstd output is not deterministic")
	}

	entries := readTarZstdTest(t, firstArchive)
	if !bytes.Equal(entries["index.html"], indexHTML) || !bytes.Equal(entries["assets/app.js"], scriptJS) {
		t.Fatalf("unpacked entries mismatch: %v", entries)
	}

	filesArchive := filepath.Join(t.TempDir(), "stub.tar.zst")
	if err := PackFilesTarZstd(map[string][]byte{"index.html": indexHTML}, filesArchive); err != nil {
		t.Fatalf("PackFilesTarZstd: %v", err)
	}
	stubEntries := readTarZstdTest(t, filesArchive)
	if !bytes.Equal(stubEntries["index.html"], indexHTML) || len(stubEntries) != 1 {
		t.Fatalf("stub entries mismatch: %v", stubEntries)
	}
}
