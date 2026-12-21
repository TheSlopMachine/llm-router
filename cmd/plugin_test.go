package cmd

import (
	"io"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testLibrarySource = `local library = require("library")
library.manifest { id = "example/helper", version = "1.0.0", api = "3.0" }
return {}
`

const testPluginSource = `local plugin = require("plugin")
plugin.manifest { id = "example/echo", name = "Echo", version = "1.0.0", api = "3.0", hosts = { "example.com" },
  libraries = { ["example/helper"] = "^1.0" } }
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The store layout keeps libraries beside the plugins directory; a library
// in the plugins directory is found too and is never installed as a plugin.
func TestLocalInstallFindsLibraries(t *testing.T) {
	store := t.TempDir()
	plugins := filepath.Join(store, "llm-router-plugins")
	writeFile(t, filepath.Join(plugins, "echo.lua"), testPluginSource)
	writeFile(t, filepath.Join(plugins, "inline.lua"), strings.Replace(testLibrarySource, "example/helper", "example/inline", 1))
	writeFile(t, filepath.Join(plugins, "echo.test.lua"), "-- test")
	writeFile(t, filepath.Join(store, "llm-router-libraries", "helper.lua"), testLibrarySource)

	files, err := pluginSources([]string{plugins})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0]) != "echo.lua" {
		t.Fatalf("plugin files %v", files)
	}
	finder := &libraryFinder{byDirectory: map[string][]libraryFile{}}
	libraries, err := finder.find(files[0])
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, library := range libraries {
		names = append(names, library.name)
	}
	if strings.Join(names, ",") != "inline.lua,helper.lua" {
		t.Fatalf("libraries %v", names)
	}

	body, contentType, err := uploadBody([]byte(testPluginSource), libraries)
	if err != nil {
		t.Fatal(err)
	}
	_, parameters, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(strings.NewReader(string(body)), parameters["boundary"])
	parts := []string{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, part.FormName()+":"+part.FileName())
	}
	if strings.Join(parts, ",") != "source:plugin.lua,library:inline.lua,library:helper.lua" {
		t.Fatalf("parts %v", parts)
	}
}

func TestUploadWithoutLibrariesIsTheSource(t *testing.T) {
	body, contentType, err := uploadBody([]byte(testPluginSource), nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != testPluginSource || contentType != "application/octet-stream" {
		t.Fatalf("body %q type %q", body, contentType)
	}
}

func TestSameLibrariesComparesLocks(t *testing.T) {
	installed := []libraryLockView{{ID: "a", SHA256: "1"}, {ID: "b", SHA256: "2"}}
	if !sameLibraries(installed, []libraryLockView{{ID: "b", SHA256: "2"}, {ID: "a", SHA256: "1"}}) {
		t.Fatal("the same locks in another order differ")
	}
	if sameLibraries(installed, []libraryLockView{{ID: "a", SHA256: "1"}, {ID: "b", SHA256: "3"}}) {
		t.Fatal("a changed library counts as the same")
	}
}
