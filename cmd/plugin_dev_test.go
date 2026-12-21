package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRouter answers the plugin endpoints the commands call. A source that
// contains "broken" fails the preview.
type fakeRouter struct {
	installs int
	removed  []string
}

func (router *fakeRouter) client(t *testing.T) *adminClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pluginsPath, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "example/echo", "version": "0.9.0", "type_keys": []string{"echo"}}})
	})
	mux.HandleFunc("POST "+pluginsPath+"/preview-file", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("broken")) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"plugin.lua:1: broken"}`))
			return
		}
		preview := map[string]any{"id": "example/echo", "version": "1.0.0", "permissions": map[string]any{"digest": "d1"}}
		if bytes.Contains(body, []byte("example/helper")) {
			preview["libraries"] = []libraryLockView{{ID: "example/helper", Version: "1.0.0", SHA256: "s1"}}
		}
		_ = json.NewEncoder(w).Encode(preview)
	})
	mux.HandleFunc("POST "+pluginsPath+"/install-file", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("permissions_digest") != "d1" {
			t.Errorf("digest %q", r.URL.RawQuery)
		}
		router.installs++
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("DELETE "+pluginsPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		router.removed = append(router.removed, r.PathValue("id"))
		_, _ = w.Write([]byte(`{}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &adminClient{base: server.URL, client: server.Client()}
}

func approveAll(t *testing.T) {
	t.Helper()
	previous := pluginOptions
	pluginOptions.yes = true
	t.Cleanup(func() { pluginOptions = previous })
}

func TestDevReinstallsStableSavesAndKeepsGoingAfterAFailedCheck(t *testing.T) {
	approveAll(t)
	router := &fakeRouter{}
	var output strings.Builder
	installer, err := newPluginInstaller(router.client(t), &output)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "echo.lua")
	session := &pluginDevSession{file: file, installer: installer, output: &output}
	poll := func(wantInstalls int) {
		t.Helper()
		if err := session.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if router.installs != wantInstalls {
			t.Fatalf("installs %d, want %d\n%s", router.installs, wantInstalls, output.String())
		}
	}
	poll(0) // The file does not exist yet.
	writeFile(t, file, "-- one")
	poll(0) // The first read may be half a save.
	poll(1)
	poll(1)
	writeFile(t, file, "-- broken")
	poll(1)
	poll(1)
	if !strings.Contains(output.String(), "plugin.lua:1: broken") {
		t.Fatalf("the failed check is not shown:\n%s", output.String())
	}
	if session.pluginID != "example/echo" {
		t.Fatalf("a failed check loses the plugin id: %q", session.pluginID)
	}
	writeFile(t, file, "-- two")
	poll(1)
	poll(2)
	writeFile(t, filepath.Join(filepath.Dir(file), "helper.lua"), testLibrarySource)
	poll(2)
	poll(3) // A saved library reinstalls the plugin too.
}

func TestRemoveDeletesAnInstalledPlugin(t *testing.T) {
	approveAll(t)
	router := &fakeRouter{}
	client := router.client(t)
	var output strings.Builder
	input := bufio.NewReader(strings.NewReader(""))
	if err := removePlugin(context.Background(), client, input, &output, "example/missing"); err == nil {
		t.Fatal("removing an unknown plugin succeeds")
	}
	if err := removePlugin(context.Background(), client, input, &output, "example/echo"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(router.removed, ",") != "example/echo" {
		t.Fatalf("removed %v", router.removed)
	}
}
