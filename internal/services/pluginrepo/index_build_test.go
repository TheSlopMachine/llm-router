package pluginrepo

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const indexLibrarySource = `local library = require("library")
library.manifest { id = "example/helper", version = "1.2.0", api = "3.0" }
return {}
`

func indexPluginSource(id, libraryRange string) string {
	libraries := ""
	if libraryRange != "" {
		libraries = `, libraries = { ["example/helper"] = "` + libraryRange + `" }`
	}
	return `local plugin = require("plugin")
plugin.manifest { id = "` + id + `", name = "Demo", version = "1.0.0", api = "3.0", hosts = { "example.com" }` + libraries + ` }
`
}

func writeRepositoryFile(t *testing.T, root, name, content string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildIndexKeepsOrderAndListsLibraries(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, IndexFile, `{"title":"Store","description":"Plugins","plugins":["zeta.lua","gone.lua"]}`)
	writeRepositoryFile(t, root, "llm-router-plugins/alpha.lua", indexPluginSource("example/alpha", "^1.0"))
	writeRepositoryFile(t, root, "llm-router-plugins/zeta.lua", indexPluginSource("example/zeta", ""))
	writeRepositoryFile(t, root, "llm-router-plugins/zeta.test.lua", "-- test")
	writeRepositoryFile(t, root, "llm-router-libraries/helper.lua", indexLibrarySource)

	body, err := BuildIndex(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var index repositoryIndex
	if err := json.Unmarshal(body, &index); err != nil {
		t.Fatal(err)
	}
	want := repositoryIndex{Title: "Store", Description: "Plugins", Plugins: []string{"zeta.lua", "alpha.lua"}, Libraries: []string{"helper.lua"}}
	if !reflect.DeepEqual(index, want) {
		t.Fatalf("index = %+v, want %+v", index, want)
	}
}

func TestBuildIndexRefusesUnmatchedRanges(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "llm-router-plugins/alpha.lua", indexPluginSource("example/alpha", "^2.0"))
	writeRepositoryFile(t, root, "llm-router-libraries/helper.lua", indexLibrarySource)
	_, err := BuildIndex(root, "Store", "")
	if err == nil || !strings.Contains(err.Error(), "no published version of library example/helper matches ^2.0") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildIndexChecksLibraryFileNames(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "llm-router-plugins/alpha.lua", indexPluginSource("example/alpha", ""))
	writeRepositoryFile(t, root, "llm-router-libraries/helper@1.2.0.lua", indexLibrarySource)
	if _, err := BuildIndex(root, "Store", ""); err != nil {
		t.Fatalf("versioned file name: %v", err)
	}
	writeRepositoryFile(t, root, "llm-router-libraries/other.lua", indexLibrarySource)
	if _, err := BuildIndex(root, "Store", ""); err == nil {
		t.Fatal("a library named after another id was accepted")
	}
}

func TestBuildIndexNeedsTitle(t *testing.T) {
	root := t.TempDir()
	writeRepositoryFile(t, root, "llm-router-plugins/alpha.lua", indexPluginSource("example/alpha", ""))
	if _, err := BuildIndex(root, "", ""); !errors.Is(err, ErrIndexTitle) {
		t.Fatalf("err = %v", err)
	}
}
