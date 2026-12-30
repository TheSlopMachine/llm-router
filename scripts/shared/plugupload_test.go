package shared

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInstallPluginComparesSourceDigestAndLibraries(t *testing.T) {
	firstSource := []byte("-- version 1.0.0 first")
	secondSource := []byte("-- version 1.0.0 second")
	firstLibraries := []LibraryLockView{{ID: "example/a", Version: "1.0.0", SHA256: "sha-a1"}}
	secondLibraries := []LibraryLockView{{ID: "example/a", Version: "1.0.0", SHA256: "sha-a2"}}

	var installedRows []PluginRow
	var previewLibraries []LibraryLockView
	var installCalls int

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/llm-router/dashboard/plugins/preview-file":
			_ = json.NewEncoder(w).Encode(PluginPreview{
				ID:          "example/demo",
				DisplayName: "Demo",
				Version:     "1.0.0",
				PluginAPI:   "3.0.0",
				TypeKeys:    []string{"demo"},
				Libraries:   previewLibraries,
				Permissions: struct {
					Digest string `json:"digest"`
				}{Digest: "perm-1"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/llm-router/dashboard/plugins":
			_ = json.NewEncoder(w).Encode(installedRows)
		case r.Method == http.MethodPost && r.URL.Path == "/api/llm-router/dashboard/plugins/install-file":
			installCalls++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	// Identical version, API, source digest, and libraries skips the install.
	installedRows = []PluginRow{{
		ID:           "example/demo",
		Version:      "1.0.0",
		PluginAPI:    "3.0.0",
		TypeKeys:     []string{"demo"},
		SourceDigest: sourceDigest(firstSource),
		Libraries:    firstLibraries,
	}}
	previewLibraries = firstLibraries
	_, installed, err := InstallPlugin(server.URL, PluginUpload{Source: firstSource})
	if err != nil {
		t.Fatalf("identical source install: %v", err)
	}
	if installed || installCalls != 0 {
		t.Fatalf("expected skip for identical source and libraries, got installed=%v calls=%d", installed, installCalls)
	}

	// Same version and API with changed source bytes reinstalls.
	_, installed, err = InstallPlugin(server.URL, PluginUpload{Source: secondSource})
	if err != nil {
		t.Fatalf("changed source install: %v", err)
	}
	if !installed || installCalls != 1 {
		t.Fatalf("expected reinstall for changed source, got installed=%v calls=%d", installed, installCalls)
	}

	// Same version, API, and source bytes with a changed library lock reinstalls.
	previewLibraries = secondLibraries
	_, installed, err = InstallPlugin(server.URL, PluginUpload{Source: firstSource})
	if err != nil {
		t.Fatalf("changed library install: %v", err)
	}
	if !installed || installCalls != 2 {
		t.Fatalf("expected reinstall for changed library lock, got installed=%v calls=%d", installed, installCalls)
	}
}
