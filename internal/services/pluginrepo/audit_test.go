package pluginrepo

import (
	"bytes"
	"compress/zlib"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

func TestDecodeStoredGitObjectRejectsOversizedPayload(t *testing.T) {
	if _, err := decodeStoredGitObject(plumbing.BlobObject, maxGitObjectBytes+1, nil); err == nil {
		t.Fatal("expected oversized declared git object to be rejected")
	}

	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	chunk := bytes.Repeat([]byte("a"), 1<<20)
	for i := 0; i < (maxGitObjectBytes>>20)+1; i++ {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatalf("write zlib payload: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zlib writer: %v", err)
	}

	if _, err := decodeStoredGitObject(plumbing.BlobObject, 1, compressed.Bytes()); err == nil {
		t.Fatal("expected decompressed git object over limit to be rejected")
	}
}

func TestIndexProviderDefaultClientBlocksLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plugins":[]}`))
	}))
	defer server.Close()

	service := New(nil)
	if _, err := service.index.client.Do(mustNewRequest(t, server.URL)); err == nil {
		t.Fatal("expected default pluginrepo HTTP client to block loopback addresses")
	}
}

func mustNewRequest(t *testing.T, rawURL string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	return req
}
