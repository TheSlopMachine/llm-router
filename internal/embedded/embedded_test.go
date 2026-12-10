package embedded

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/klauspost/compress/zstd"
)

func encodeZstd(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	encoder, err := zstd.NewWriter(&buffer, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("new zstd encoder: %v", err)
	}
	if _, err := encoder.Write(payload); err != nil {
		t.Fatalf("write zstd payload: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close zstd encoder: %v", err)
	}
	return buffer.Bytes()
}

type tarTestEntry struct {
	name     string
	content  []byte
	typeflag byte
}

func encodeTarZstd(t *testing.T, entries []tarTestEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	encoder, err := zstd.NewWriter(&buffer, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("new zstd encoder: %v", err)
	}
	tarWriter := tar.NewWriter(encoder)
	for _, entry := range entries {
		flag := entry.typeflag
		if flag == 0 {
			flag = tar.TypeReg
		}
		header := &tar.Header{
			Name:     entry.name,
			Mode:     0o644,
			Size:     int64(len(entry.content)),
			Typeflag: flag,
			ModTime:  time.Unix(0, 0),
		}
		if flag == tar.TypeDir {
			header.Mode = 0o755
			header.Size = 0
		}
		if flag == tar.TypeSymlink {
			header.Linkname = "/etc/passwd"
			header.Size = 0
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatalf("write tar header %q: %v", entry.name, err)
		}
		if flag == tar.TypeReg && len(entry.content) > 0 {
			if _, err := tarWriter.Write(entry.content); err != nil {
				t.Fatalf("write tar body %q: %v", entry.name, err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close zstd encoder: %v", err)
	}
	return buffer.Bytes()
}

func TestDecompress(t *testing.T) {
	original := []byte(strings.Repeat("llm-router-zstd-payload-", 128))
	compressed := encodeZstd(t, original)

	decompressed, err := Decompress(compressed, int64(len(original)))
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if !bytes.Equal(decompressed, original) {
		t.Fatalf("decompressed mismatch: got %d bytes, want %d bytes", len(decompressed), len(original))
	}

	if _, err := Decompress(compressed, int64(len(original)-1)); err == nil {
		t.Fatal("expected size limit error")
	}
	if _, err := Decompress(compressed, 0); err == nil {
		t.Fatal("expected invalid limit error")
	}
	if _, err := Decompress([]byte("not-zstd"), 1024); err == nil {
		t.Fatal("expected corrupt payload error")
	}
}

func TestOpenTarZstdFSConformance(t *testing.T) {
	archive := encodeTarZstd(t, []tarTestEntry{
		{name: "./index.html", content: []byte("<!doctype html><html><body>ok</body></html>")},
		{name: "assets/app.js", content: []byte("console.log('ready');")},
		{name: "icons/logo.svg", content: []byte("<svg></svg>")},
		{name: "empty", typeflag: tar.TypeDir},
	})

	fileSystem, err := OpenTarZstdFS(archive, 1<<20)
	if err != nil {
		t.Fatalf("open tar.zst fs: %v", err)
	}
	if err := fstest.TestFS(fileSystem, "index.html", "assets/app.js", "icons/logo.svg", "empty"); err != nil {
		t.Fatalf("fstest.TestFS: %v", err)
	}
}

func TestOpenTarZstdFSRejectsUnsafeAndOversizedArchives(t *testing.T) {
	cases := []struct {
		name  string
		entry tarTestEntry
		limit int64
	}{
		{
			name:  "path traversal",
			entry: tarTestEntry{name: "../escape.txt", content: []byte("bad")},
			limit: 1024,
		},
		{
			name:  "absolute path",
			entry: tarTestEntry{name: "/etc/passwd", content: []byte("bad")},
			limit: 1024,
		},
		{
			name:  "symlink entry",
			entry: tarTestEntry{name: "link", typeflag: tar.TypeSymlink},
			limit: 1024,
		},
		{
			name:  "exceeds total size limit",
			entry: tarTestEntry{name: "large.bin", content: bytes.Repeat([]byte("a"), 256)},
			limit: 128,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			archive := encodeTarZstd(t, []tarTestEntry{testCase.entry})
			if _, err := OpenTarZstdFS(archive, testCase.limit); err == nil {
				t.Fatalf("expected error for %s", testCase.name)
			}
		})
	}
}

func TestMemoryFSHTTPServingAndSeek(t *testing.T) {
	scriptBody := []byte("export const answer = 42;\n")
	archive := encodeTarZstd(t, []tarTestEntry{
		{name: "assets/app.js", content: scriptBody},
	})
	fileSystem, err := OpenTarZstdFS(archive, 1<<20)
	if err != nil {
		t.Fatalf("open tar.zst fs: %v", err)
	}

	fileServer := http.FileServer(http.FS(fileSystem))
	request := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	recorder := httptest.NewRecorder()
	fileServer.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("FileServer status = %d, want 200", recorder.Code)
	}
	if !bytes.Equal(recorder.Body.Bytes(), scriptBody) {
		t.Fatalf("FileServer body = %q, want %q", recorder.Body.String(), string(scriptBody))
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "javascript") {
		t.Fatalf("Content-Type = %q, want javascript", contentType)
	}

	opened, err := fileSystem.Open("assets/app.js")
	if err != nil {
		t.Fatalf("open asset: %v", err)
	}
	defer opened.Close()
	seeker, ok := opened.(io.ReadSeeker)
	if !ok {
		t.Fatal("opened file does not implement io.ReadSeeker")
	}
	info, err := opened.Stat()
	if err != nil {
		t.Fatalf("stat asset: %v", err)
	}
	rangeRequest := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	rangeRequest.Header.Set("Range", "bytes=0-5")
	rangeRecorder := httptest.NewRecorder()
	http.ServeContent(rangeRecorder, rangeRequest, info.Name(), info.ModTime(), seeker)
	if rangeRecorder.Code != http.StatusPartialContent || rangeRecorder.Body.String() != "export" {
		t.Fatalf("ServeContent range = %d %q, want 206 %q", rangeRecorder.Code, rangeRecorder.Body.String(), "export")
	}
}
