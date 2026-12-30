package pluginrepo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func librarySource(version string) string {
	return fmt.Sprintf("local library = require(\"library\")\nlibrary.manifest { id = \"tester/helper\", version = %q, api = \"3.0\" }\nreturn {}\n", version)
}

func requireCachedLibrary(t *testing.T, libraries []luaplugin.Library, version string) {
	t.Helper()
	versionRange, err := luaplugin.ParseVersionRange("^1.0")
	if err != nil {
		t.Fatal(err)
	}
	library, err := BestLibrary(libraries, "tester/helper", versionRange)
	if err != nil {
		t.Fatalf("best library: %v", err)
	}
	if library.Version != version {
		t.Fatalf("library version %q, want %q", library.Version, version)
	}
}

func TestCachedLibrariesOfAnIndexRepositoryNeedNoNetwork(t *testing.T) {
	mux := http.NewServeMux()
	serve := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
	}
	serve("/llm-router-plugins/index.json", `{"title":"Store","plugins":["demo.lua"],"libraries":["old.lua","new.lua"]}`)
	serve("/llm-router-plugins/demo.lua", pluginSourceForVersion("1.0.0"))
	serve("/llm-router-libraries/old.lua", librarySource("1.0.0"))
	serve("/llm-router-libraries/new.lua", librarySource("1.2.0"))
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	service := New(database)
	service.index.client = server.Client()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	repository, err := service.AddRepo(ctx, server.URL+"/llm-router-plugins/index.json")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := service.Sync(ctx, repository.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	server.Close()

	cached, err := CachedLibraries(ctx, database.Cache)
	if err != nil {
		t.Fatalf("cached: %v", err)
	}
	requireCachedLibrary(t, cached, "1.2.0")
	// The service serves the same sources without the server.
	served, err := service.Libraries(ctx, repository.ID)
	if err != nil {
		t.Fatalf("libraries: %v", err)
	}
	requireCachedLibrary(t, served, "1.2.0")
}

func TestCachedLibrariesOfAGitRepository(t *testing.T) {
	directory := t.TempDir()
	repository, err := git.PlainInit(directory, false)
	if err != nil {
		t.Fatal(err)
	}
	worktree, err := repository.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	commitTestFile(t, worktree, directory, "llm-router-plugins/index.json", `{"title":"Git Store","plugins":["demo.lua"],"libraries":["helper.lua"]}`, "index", at)
	commitTestFile(t, worktree, directory, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.0.0"), "plugin", at.Add(time.Minute))
	commitTestFile(t, worktree, directory, "llm-router-libraries/helper.lua", librarySource("1.1.0"), "library", at.Add(2*time.Minute))
	server := newGitHTTPServer(t, directory)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	service := New(database)
	service.SetHTTPClient(server.Client())
	if _, err := service.AddRepo(ctx, server.URL+"/repo.git"); err != nil {
		t.Fatalf("add: %v", err)
	}
	server.Close()
	cached, err := CachedLibraries(ctx, database.Cache)
	if err != nil {
		t.Fatalf("cached: %v", err)
	}
	requireCachedLibrary(t, cached, "1.1.0")
}
