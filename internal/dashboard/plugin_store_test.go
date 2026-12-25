package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/repository"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"gorm.io/gorm/clause"
)

// seedPluginRepo inserts one plugin_repositories row directly through the
// typed repository: the dashboard tests fixture repository state without
// network fetches.
func seedPluginRepo(t *testing.T, database *db.Database, identifier, kind, indexURL string) {
	t.Helper()
	rows := []record.PluginRepository{{
		ID:       identifier,
		Kind:     kind,
		IndexURL: indexURL,
		AddedAt:  time.Now().UTC(),
	}}
	if err := repository.NewGormRepository[record.PluginRepository](database.Handle, "id").Upsert(context.Background(), rows...); err != nil {
		t.Fatalf("seed repository: %v", err)
	}
}

// A repository that fails to list must still report files as an empty
// array, never null: the frontend reads entry.files.length unconditionally.
func TestStoreSearchErrorRepoReturnsEmptyFiles(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/unreachable", "index", "http://127.0.0.1:1/index.json")

	h := &Handler{repositoryService: repositoryService, luaService: luaService}
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/search", nil)
	recorder := httptest.NewRecorder()
	h.apiStoreSearch(recorder, request)

	var body struct {
		Repos []map[string]json.RawMessage `json:"repos"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Repos) != 1 {
		t.Fatalf("repos: got %d, want 1", len(body.Repos))
	}
	if got := strings.TrimSpace(string(body.Repos[0]["files"])); got != "[]" {
		t.Fatalf("files: got %s, want []", got)
	}
	if len(body.Repos[0]["error"]) <= 2 {
		t.Fatalf("error must describe the failure, got %s", body.Repos[0]["error"])
	}
}

// Updates expose the upstream permissions so the UI confirms their changes.
func TestStoreUpdatesExposeNewPermissions(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Upd store","description":"Upd plugins","plugins":["a.lua"]}`))
	})
	mux.HandleFunc("/files/a.lua", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testPluginSource("tester/upd", "Upd", "1.1.0", "upd-type", []string{"old.example.com", "new.example.com"}, "")))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/upd", "index", server.URL+"/files/index.json")
	ctx := context.Background()
	installed := testPluginSource("tester/upd", "Upd", "1.0.0", "upd-type", []string{"old.example.com"}, "")
	if _, err := luaService.InstallSQLite(ctx, []byte(installed), luaplugin.PluginOrigin{RepoID: "index/upd", Path: "llm-router-plugins/a.lua"}); err != nil {
		t.Fatalf("install: %v", err)
	}

	h := &Handler{repositoryService: repositoryService, luaService: luaService}
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil)
	recorder := httptest.NewRecorder()
	h.apiStoreUpdates(recorder, request)

	var body struct {
		Updates []struct {
			PluginID       string                `json:"plugin_id"`
			Current        string                `json:"current"`
			Latest         string                `json:"latest"`
			NewPermissions luaplugin.Permissions `json:"new_permissions"`
			Available      bool                  `json:"update_available"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Updates) != 1 {
		t.Fatalf("updates: got %d, want 1", len(body.Updates))
	}
	update := body.Updates[0]
	if !update.Available || update.Current != "1.0.0" || update.Latest != "1.1.0" {
		t.Fatalf("version: %+v", update)
	}
	permissions := update.NewPermissions
	if len(permissions.Hosts) != 2 || permissions.Hosts[0] != "new.example.com" || permissions.Hosts[1] != "old.example.com" {
		t.Fatalf("new hosts: %+v", update)
	}
	if permissions.Unsafe || permissions.Docker != nil || permissions.Digest == "" {
		t.Fatalf("permissions: %+v", permissions)
	}
}

// Search returns live index titles and descriptions with the files.
func TestStoreSearchReturnsIndexTitle(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Titled store","description":"Titled plugins","plugins":["a.lua"]}`))
	})
	mux.HandleFunc("/files/a.lua", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testPluginSource("tester/titled", "Titled", "1.0.0", "titled-type", []string{"example.com"}, "")))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/titled", "index", server.URL+"/files/index.json")

	h := &Handler{repositoryService: repositoryService, luaService: luaService}
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/search", nil)
	recorder := httptest.NewRecorder()
	h.apiStoreSearch(recorder, request)

	var body struct {
		Repos []struct {
			Repo struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"repo"`
			Files []struct {
				Path string `json:"path"`
			} `json:"files"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Repos) != 1 {
		t.Fatalf("repos: got %d, want 1", len(body.Repos))
	}
	if body.Repos[0].Repo.Title != "Titled store" || body.Repos[0].Repo.Description != "Titled plugins" {
		t.Fatalf("repository view: %+v", body.Repos[0].Repo)
	}
	if len(body.Repos[0].Files) != 1 || body.Repos[0].Files[0].Path != "llm-router-plugins/a.lua" {
		t.Fatalf("files: %+v", body.Repos[0].Files)
	}
}

func TestStoreSearchAndUpdatesRejectIncompatiblePluginAPI(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Compat store","description":"Compat plugins","plugins":["old.lua"]}`))
	})
	mux.HandleFunc("/files/old.lua", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testPluginSource("tester/old", "Old", "2.0.0", "old-type", []string{"example.com"}, "2.0")))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/compat", "index", server.URL+"/files/index.json")

	// Install a compatible version first, then check store search and updates against an upstream on an older API.
	ctx := context.Background()
	installed := testPluginSource("tester/old", "Old", "1.0.0", "old-type", []string{"example.com"}, "")
	if _, err := luaService.InstallSQLite(ctx, []byte(installed), luaplugin.PluginOrigin{RepoID: "index/compat", Path: "llm-router-plugins/old.lua"}); err != nil {
		t.Fatalf("install: %v", err)
	}

	h := &Handler{repositoryService: repositoryService, luaService: luaService}

	searchReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/search", nil)
	searchRec := httptest.NewRecorder()
	h.apiStoreSearch(searchRec, searchReq)
	var searchBody struct {
		Repos []struct {
			Files []struct {
				Permissions     *luaplugin.Permissions      `json:"permissions"`
				Compatibility   *luaplugin.APICompatibility `json:"compatibility"`
				Installed       bool                        `json:"installed"`
				UpdateAvailable bool                        `json:"update_available"`
				Error           string                      `json:"error"`
			} `json:"files"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchBody); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	file := searchBody.Repos[0].Files[0]
	if file.Error != "" || file.Compatibility == nil || file.Compatibility.Compatible || file.Compatibility.Reason != "too_old" || !file.Installed || file.UpdateAvailable {
		t.Fatalf("incompatible store file must report structured compatibility without error or update: %+v", file)
	}

	updatesReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil)
	updatesRec := httptest.NewRecorder()
	h.apiStoreUpdates(updatesRec, updatesReq)
	var updatesBody struct {
		Updates []struct {
			Compatibility   *luaplugin.APICompatibility `json:"compatibility"`
			UpdateAvailable bool                        `json:"update_available"`
			Error           string                      `json:"error"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(updatesRec.Body.Bytes(), &updatesBody); err != nil {
		t.Fatalf("decode updates: %v", err)
	}
	update := updatesBody.Updates[0]
	if update.Error != "" || update.Compatibility == nil || update.Compatibility.Compatible || update.Compatibility.Reason != "too_old" || update.UpdateAvailable {
		t.Fatalf("incompatible store update must report structured compatibility with update_available=false: %+v", update)
	}
}

func TestInstallFromRepoPermissionsChangedReturnsErrorCode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Perm store","description":"Perm plugins","plugins":["a.lua"]}`))
	})
	mux.HandleFunc("/files/a.lua", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testPluginSource("tester/perm", "Perm", "1.1.0", "perm-type", []string{"new.example.com"}, "")))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/perm", "index", server.URL+"/files/index.json")

	h := &Handler{repositoryService: repositoryService, luaService: luaService}
	body := strings.NewReader(`{"repo_id":"index/perm","path":"llm-router-plugins/a.lua","permissions_digest":"stale-digest"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo", body)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.apiPluginsInstallFromRepo(recorder, request)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("status: got %d, want %d (%s)", recorder.Code, http.StatusConflict, recorder.Body.String())
	}
	if code := responseErrorCode(t, recorder); code != errorCodePermissionsChanged {
		t.Fatalf("error code: got %q, want %q", code, errorCodePermissionsChanged)
	}
}

// A newer library in range updates a plugin whose own version stays. The
// digest the update shows is the one the install accepts.
func TestStoreUpdatesOfferNewerLibraries(t *testing.T) {
	const pluginSource = `local plugin = require("plugin")
plugin.manifest { id = "tester/shared", name = "Shared", version = "1.0.0", api = "3.0", hosts = { "example.com" }, libraries = { ["tester/helper"] = "^1.0" } }
local helper = require("tester/helper")
plugin.provider("shared", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	library := func(version string) string {
		return fmt.Sprintf("local library = require(\"library\")\nlibrary.manifest { id = \"tester/helper\", version = %q, api = \"3.0\" }\nreturn {}\n", version)
	}
	index := `{"title":"Shared store","description":"Shared","plugins":["a.lua"],"libraries":["helper.lua"]}`
	files := map[string]string{
		"/llm-router-plugins/index.json":   index,
		"/llm-router-plugins/a.lua":        pluginSource,
		"/llm-router-libraries/helper.lua": library("1.0.0"),
	}
	var filesMutex sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filesMutex.Lock()
		content, ok := files[r.URL.Path]
		filesMutex.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(content))
	}))
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	luaService.SetLibraryResolver(repositoryService.ResolveLibrary)
	seedPluginRepo(t, database, "index/shared", "index", server.URL+"/llm-router-plugins/index.json")
	h := &Handler{repositoryService: repositoryService, luaService: luaService}

	type updateView struct {
		NewPermissions luaplugin.Permissions     `json:"new_permissions"`
		Available      bool                      `json:"update_available"`
		Libraries      []luaplugin.LibraryUpdate `json:"libraries"`
		Error          string                    `json:"error"`
	}
	checkUpdate := func() updateView {
		t.Helper()
		recorder := httptest.NewRecorder()
		h.apiStoreUpdates(recorder, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil))
		var body struct {
			Updates []updateView `json:"updates"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(body.Updates) != 1 || body.Updates[0].Error != "" {
			t.Fatalf("updates: %s", recorder.Body.String())
		}
		return body.Updates[0]
	}
	install := func(digest string) {
		t.Helper()
		body := fmt.Sprintf(`{"repo_id":"index/shared","path":"llm-router-plugins/a.lua","permissions_digest":%q}`, digest)
		request := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		h.apiPluginsInstallFromRepo(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("install: %d %s", recorder.Code, recorder.Body.String())
		}
	}

	install(h.latestCompatible(context.Background(), "index/shared", "llm-router-plugins/a.lua").Permissions.Digest)
	if update := checkUpdate(); update.Available || update.Libraries == nil || len(update.Libraries) != 0 {
		t.Fatalf("fresh install: %+v", update)
	}

	filesMutex.Lock()
	files["/llm-router-libraries/helper.lua"] = library("1.1.0")
	filesMutex.Unlock()
	if err := repositoryService.Sync(context.Background(), "index/shared"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	update := checkUpdate()
	want := luaplugin.LibraryUpdate{ID: "tester/helper", Current: "1.0.0", Latest: "1.1.0"}
	if !update.Available || len(update.Libraries) != 1 || update.Libraries[0] != want {
		t.Fatalf("newer library: %+v", update)
	}
	install(update.NewPermissions.Digest)
	if update := checkUpdate(); update.Available {
		t.Fatalf("after the update: %+v", update)
	}
}

func TestDescribeFilesBoundsConcurrency(t *testing.T) {
	var inFlight atomic.Int32
	var peak atomic.Int32
	const fileCount = 24
	mux := http.NewServeMux()
	files := make([]pluginrepo.RepoFile, 0, fileCount)
	pluginNames := make([]string, 0, fileCount)
	for i := 0; i < fileCount; i++ {
		name := fmt.Sprintf("p%02d.lua", i)
		pluginNames = append(pluginNames, fmt.Sprintf(`"%s"`, name))
		files = append(files, pluginrepo.RepoFile{Path: "llm-router-plugins/" + name})
		mux.HandleFunc("/files/"+name, func(w http.ResponseWriter, r *http.Request) {
			current := inFlight.Add(1)
			for {
				previous := peak.Load()
				if current <= previous || peak.CompareAndSwap(previous, current) {
					break
				}
			}
			defer inFlight.Add(-1)
			time.Sleep(25 * time.Millisecond)
			_, _ = w.Write([]byte(testPluginSource("tester/p", "P", "1.0.0", "t", []string{"example.com"}, "")))
		})
	}
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"title":"Many","description":"Many","plugins":[%s]}`, strings.Join(pluginNames, ","))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	repositoryService.SetHTTPClient(server.Client())
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	seedPluginRepo(t, database, "index/many", "index", server.URL+"/files/index.json")

	handler := &Handler{repositoryService: repositoryService, luaService: luaService}
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/search", nil)
	got := handler.describeFiles(request, "index/many", files)
	if len(got) != fileCount {
		t.Fatalf("describeFiles returned %d entries, want %d", len(got), fileCount)
	}
	if peak.Load() > maxConcurrentStoreFetches {
		t.Fatalf("peak concurrent fetches = %d, want <= %d", peak.Load(), maxConcurrentStoreFetches)
	}
}

// A repository whose HEAD moved to a future plugin API or unparseable format
// must still serve the latest compatible commit for search, install, updates
// of outdated plugins, and version history.
func TestStoreForwardCompatPicksLatestCompatibleCommit(t *testing.T) {
	repoDir := t.TempDir()
	gitRepo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := gitRepo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	commitFile := func(relPath, content, message string, when time.Time) string {
		t.Helper()
		full := filepath.Join(repoDir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := worktree.Add(relPath); err != nil {
			t.Fatalf("add: %v", err)
		}
		hash, err := worktree.Commit(message, &git.CommitOptions{
			Author: &object.Signature{Name: "Tester", Email: "tester@example.com", When: when},
		})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		return hash.String()
	}

	baseTime := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	commitFile("llm-router-plugins/index.json", `{"title":"Compat Git","description":"Git store","plugins":["demo.lua","futureonly.lua"]}`, "index", baseTime)
	c1 := commitFile("llm-router-plugins/demo.lua", testPluginSource("tester/demo", "Demo", "1.0.0", "demo-type", []string{"example.com"}, ""), "v1.0.0", baseTime.Add(time.Minute))
	c2 := commitFile("llm-router-plugins/demo.lua", testPluginSource("tester/demo", "Demo", "1.1.0", "demo-type", []string{"example.com"}, ""), "v1.1.0", baseTime.Add(2*time.Minute))
	// Future API 4.0 with an extra unknown manifest field.
	c3 := commitFile("llm-router-plugins/demo.lua", `local plugin = require("plugin")
plugin.manifest { id = "tester/demo", name = "Demo", version = "2.0.0", api = "4.0", hosts = { "example.com" }, future_flag = true }
`, "v2.0.0 api 4.0", baseTime.Add(3*time.Minute))
	// Future format that fails ParseManifest completely.
	commitFile("llm-router-plugins/demo.lua", `-- future syntax without plugin.manifest`, "v3.0.0 new syntax", baseTime.Add(4*time.Minute))
	// Plugin that only exists for future API 4.0.
	commitFile("llm-router-plugins/futureonly.lua", `local plugin = require("plugin")
plugin.manifest { id = "tester/futureonly", name = "Future Only", version = "1.0.0", api = "4.0", hosts = { "example.com" }, future_flag = true }
`, "future only", baseTime.Add(5*time.Minute))

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	ctx := context.Background()
	repoID := "git/local-compat"
	if err := repository.NewGormRepository[record.PluginRepository](database.Handle, "id").Upsert(ctx, record.PluginRepository{
		ID:        repoID,
		Kind:      pluginrepo.RepoKindGit,
		SourceURL: repoDir,
		AddedAt:   baseTime,
	}); err != nil {
		t.Fatalf("seed git repo: %v", err)
	}
	if err := repositoryService.Sync(ctx, repoID); err != nil {
		t.Fatalf("sync local git repo: %v", err)
	}

	h := &Handler{repositoryService: repositoryService, luaService: luaService}

	// 1. Search picks c2 (v1.1.0) cleanly with no error spam, and marks futureonly as too_new without error.
	searchRec := httptest.NewRecorder()
	h.apiStoreSearch(searchRec, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/search", nil))
	var searchBody struct {
		Repos []struct {
			Files []storeFileView `json:"files"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchBody); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	filesByPath := map[string]storeFileView{}
	for _, f := range searchBody.Repos[0].Files {
		filesByPath[f.Path] = f
	}
	demoFile := filesByPath["llm-router-plugins/demo.lua"]
	if demoFile.Version != "1.1.0" || demoFile.Commit != c2 || demoFile.Error != "" || demoFile.Permissions == nil || demoFile.Compatibility == nil || !demoFile.Compatibility.Compatible {
		t.Fatalf("expected c2 v1.1.0 compatible, got %+v", demoFile)
	}
	futureFile := filesByPath["llm-router-plugins/futureonly.lua"]
	if futureFile.Error != "" || futureFile.Compatibility == nil || futureFile.Compatibility.Compatible || futureFile.Compatibility.Reason != "too_new" {
		t.Fatalf("expected structured too_new for futureonly, got %+v", futureFile)
	}

	// 2. Seed an outdated (API 2.0) installed copy of tester/demo pointing to this repo.
	legacyRow := record.Plugin{
		ID:                 "tester/demo",
		DisplayName:        "Demo",
		Author:             "tester",
		Version:            "0.9.0",
		PluginAPIVersion:   "2.0.0",
		Description:        "Old",
		License:            "MIT",
		OriginRepositoryID: &repoID,
		OriginPath:         "llm-router-plugins/demo.lua",
		Declarations:       map[string]any{"handlers": map[string][]string{"demo-type": {"chat"}}},
		Source:             []byte("-- old 2.0 plugin"),
		InstalledAt:        baseTime,
		UpdatedAt:          baseTime,
	}
	if err := query.Create(ctx, database.Handle, &legacyRow, clause.OnConflict{UpdateAll: true}); err != nil {
		t.Fatalf("seed legacy plugin: %v", err)
	}

	// Updates must offer c2 (v1.1.0) to replace the outdated plugin.
	updatesRec := httptest.NewRecorder()
	h.apiStoreUpdates(updatesRec, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil))
	var updatesBody struct {
		Updates []struct {
			PluginID        string                      `json:"plugin_id"`
			Latest          string                      `json:"latest"`
			Commit          string                      `json:"commit"`
			UpdateAvailable bool                        `json:"update_available"`
			Compatibility   *luaplugin.APICompatibility `json:"compatibility"`
			NewPermissions  *luaplugin.Permissions      `json:"new_permissions"`
			Error           string                      `json:"error"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(updatesRec.Body.Bytes(), &updatesBody); err != nil {
		t.Fatalf("decode updates: %v", err)
	}
	if len(updatesBody.Updates) != 1 {
		t.Fatalf("updates len = %d, want 1", len(updatesBody.Updates))
	}
	upd := updatesBody.Updates[0]
	if !upd.UpdateAvailable || upd.Latest != "1.1.0" || upd.Commit != c2 || upd.Error != "" || upd.NewPermissions == nil {
		t.Fatalf("expected compatible update to c2 for outdated plugin, got %+v", upd)
	}

	// 3. Installing without explicit commit resolves to c2 (not HEAD).
	installBody := fmt.Sprintf(`{"repo_id":%q,"path":"llm-router-plugins/demo.lua","permissions_digest":%q}`, repoID, demoFile.Permissions.Digest)
	installRec := httptest.NewRecorder()
	installReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo", strings.NewReader(installBody))
	installReq.Header.Set("Content-Type", "application/json")
	h.apiPluginsInstallFromRepo(installRec, installReq)
	if installRec.Code != http.StatusOK {
		t.Fatalf("install without commit failed: %d %s", installRec.Code, installRec.Body.String())
	}
	installed, err := luaService.GetSQLite(ctx, "tester/demo")
	if err != nil || installed.Version != "1.1.0" || installed.Origin.Commit != c2 {
		t.Fatalf("unexpected installed plugin: %+v (err=%v)", installed, err)
	}

	// 4. Versions list shows c3 as structured too_new, c2 as installed, and c1 as rollbackable with force=true.
	verReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-repos/"+repoID+"/versions?path=llm-router-plugins/demo.lua", nil)
	verReq.SetPathValue("id", repoID)
	verRec := httptest.NewRecorder()
	h.apiRepoVersions(verRec, verReq)
	var verBody struct {
		Versions []pluginVersionView `json:"versions"`
	}
	if err := json.Unmarshal(verRec.Body.Bytes(), &verBody); err != nil {
		t.Fatalf("decode versions: %v", err)
	}
	verByCommit := map[string]pluginVersionView{}
	for _, v := range verBody.Versions {
		verByCommit[v.Commit] = v
	}
	if v3 := verByCommit[c3]; v3.Version != "2.0.0" || v3.Compatibility == nil || v3.Compatibility.Reason != "too_new" || v3.Error != "" {
		t.Fatalf("expected c3 structured too_new, got %+v", v3)
	}
	if v2 := verByCommit[c2]; !v2.Installed {
		t.Fatalf("expected c2 installed, got %+v", v2)
	}
	v1 := verByCommit[c1]
	if v1.Installed || v1.Permissions == nil {
		t.Fatalf("expected c1 installable, got %+v", v1)
	}

	rollbackBody := fmt.Sprintf(`{"repo_id":%q,"path":"llm-router-plugins/demo.lua","commit":%q,"permissions_digest":%q}`, repoID, c1, v1.Permissions.Digest)
	rollbackRec := httptest.NewRecorder()
	rollbackReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo?force=true", strings.NewReader(rollbackBody))
	rollbackReq.Header.Set("Content-Type", "application/json")
	h.apiPluginsInstallFromRepo(rollbackRec, rollbackReq)
	if rollbackRec.Code != http.StatusOK {
		t.Fatalf("forced rollback to c1 failed: %d %s", rollbackRec.Code, rollbackRec.Body.String())
	}
}

func TestPluginStoreSameVersionCommitUpdate(t *testing.T) {
	repoDir := t.TempDir()
	gitRepo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := gitRepo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	commitFile := func(relPath, content, message string, when time.Time) string {
		full := filepath.Join(repoDir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := worktree.Add(relPath); err != nil {
			t.Fatalf("add: %v", err)
		}
		hash, err := worktree.Commit(message, &git.CommitOptions{
			Author: &object.Signature{Name: "Tester", Email: "tester@example.com", When: when},
		})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		return hash.String()
	}

	baseTime := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	commitFile("llm-router-plugins/index.json", `{"title":"Local Store","description":"Same version","plugins":["demo.lua"]}`, "add index", baseTime)
	firstCommit := commitFile("llm-router-plugins/demo.lua", testPluginSource("tester/demo", "Demo", "2.0.0", "demo-type", []string{"example.com"}, ""), "v2.0.0 first", baseTime.Add(time.Minute))

	database := testutil.SetupTestSQLite(t)
	repositoryService := pluginrepo.New(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	ctx := context.Background()
	repoID := "git/local-same-version"
	if err := repository.NewGormRepository[record.PluginRepository](database.Handle, "id").Upsert(ctx, record.PluginRepository{
		ID:        repoID,
		Kind:      pluginrepo.RepoKindGit,
		SourceURL: repoDir,
		AddedAt:   baseTime,
	}); err != nil {
		t.Fatalf("seed git repo: %v", err)
	}
	if err := repositoryService.Sync(ctx, repoID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}

	handler := &Handler{repositoryService: repositoryService, luaService: luaService}

	installRec := httptest.NewRecorder()
	installBody := fmt.Sprintf(`{"repo_id":%q,"path":"llm-router-plugins/demo.lua"}`, repoID)
	installReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo", strings.NewReader(installBody))
	installReq.Header.Set("Content-Type", "application/json")
	handler.apiPluginsInstallFromRepo(installRec, installReq)
	if installRec.Code != http.StatusOK {
		t.Fatalf("initial install failed: %d %s", installRec.Code, installRec.Body.String())
	}

	// Mutate demo.lua twice while keeping version = "2.0.0".
	commitFile("llm-router-plugins/demo.lua", testPluginSource("tester/demo", "Demo", "2.0.0", "demo-type", []string{"example.com"}, "")+"\n-- second\n", "v2.0.0 second", baseTime.Add(2*time.Minute))
	latestCommit := commitFile("llm-router-plugins/demo.lua", testPluginSource("tester/demo", "Demo", "2.0.0", "demo-type", []string{"example.com"}, "")+"\n-- third\n", "v2.0.0 third", baseTime.Add(3*time.Minute))
	if err := repositoryService.Sync(ctx, repoID); err != nil {
		t.Fatalf("second sync: %v", err)
	}

	// Versions list collapses the three v2.0.0 commits to latestCommit and leaves it unmarked because firstCommit is installed.
	versionsReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-repos/"+repoID+"/versions?path=llm-router-plugins/demo.lua", nil)
	versionsReq.SetPathValue("id", repoID)
	versionsRec := httptest.NewRecorder()
	handler.apiRepoVersions(versionsRec, versionsReq)
	var versionsBody struct {
		Versions []pluginVersionView `json:"versions"`
	}
	if err := json.Unmarshal(versionsRec.Body.Bytes(), &versionsBody); err != nil {
		t.Fatalf("decode versions: %v", err)
	}
	if len(versionsBody.Versions) != 1 || versionsBody.Versions[0].Commit != latestCommit || versionsBody.Versions[0].Installed {
		t.Fatalf("expected single unmarked latest v2.0.0 (%s), got %+v", latestCommit, versionsBody.Versions)
	}

	// Updates reports update_available=true with the same version tag and the newer commit.
	updatesRec := httptest.NewRecorder()
	handler.apiStoreUpdates(updatesRec, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil))
	var updatesBody struct {
		Updates []struct {
			PluginID        string `json:"plugin_id"`
			Current         string `json:"current"`
			Latest          string `json:"latest"`
			Commit          string `json:"commit"`
			UpdateAvailable bool   `json:"update_available"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(updatesRec.Body.Bytes(), &updatesBody); err != nil {
		t.Fatalf("decode updates: %v", err)
	}
	if len(updatesBody.Updates) != 1 {
		t.Fatalf("updates len = %d, want 1", len(updatesBody.Updates))
	}
	update := updatesBody.Updates[0]
	if !update.UpdateAvailable || update.Current != "2.0.0" || update.Latest != "2.0.0" || update.Commit != latestCommit {
		t.Fatalf("expected same-version update from %s to %s, got %+v", firstCommit, latestCommit, update)
	}

	// Applying the update without force installs latestCommit and clears update_available.
	applyRec := httptest.NewRecorder()
	applyBody := fmt.Sprintf(`{"repo_id":%q,"path":"llm-router-plugins/demo.lua","commit":%q}`, repoID, latestCommit)
	applyReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/plugins/install-from-repo", strings.NewReader(applyBody))
	applyReq.Header.Set("Content-Type", "application/json")
	handler.apiPluginsInstallFromRepo(applyRec, applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply update failed: %d %s", applyRec.Code, applyRec.Body.String())
	}

	afterUpdatesRec := httptest.NewRecorder()
	handler.apiStoreUpdates(afterUpdatesRec, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/plugin-store/updates", nil))
	var afterUpdatesBody struct {
		Updates []struct {
			UpdateAvailable bool `json:"update_available"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(afterUpdatesRec.Body.Bytes(), &afterUpdatesBody); err != nil {
		t.Fatalf("decode after updates: %v", err)
	}
	if len(afterUpdatesBody.Updates) != 1 || afterUpdatesBody.Updates[0].UpdateAvailable {
		t.Fatalf("expected update_available=false after updating to latest commit, got %+v", afterUpdatesBody.Updates)
	}

	afterVersionsRec := httptest.NewRecorder()
	handler.apiRepoVersions(afterVersionsRec, versionsReq)
	var afterVersionsBody struct {
		Versions []pluginVersionView `json:"versions"`
	}
	if err := json.Unmarshal(afterVersionsRec.Body.Bytes(), &afterVersionsBody); err != nil {
		t.Fatalf("decode after versions: %v", err)
	}
	if len(afterVersionsBody.Versions) != 1 || !afterVersionsBody.Versions[0].Installed {
		t.Fatalf("expected latestCommit marked installed after update, got %+v", afterVersionsBody.Versions)
	}
}
