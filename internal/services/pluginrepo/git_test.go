package pluginrepo

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"gorm.io/gorm/clause"
)

func commitTestFile(t *testing.T, worktree *git.Worktree, dir, relPath, content, message string, when time.Time) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	if _, err := worktree.Add(relPath); err != nil {
		t.Fatalf("git add %s: %v", relPath, err)
	}
	hash, err := worktree.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: "Tester", Email: "tester@example.com", When: when},
	})
	if err != nil {
		t.Fatalf("git commit %s: %v", message, err)
	}
	return hash.String()
}

type testRepoLoader struct {
	storer storer.Storer
}

func (l testRepoLoader) Load(*transport.Endpoint) (storer.Storer, error) {
	return l.storer, nil
}

func newGitHTTPServer(t *testing.T, repoDir string) *httptest.Server {
	t.Helper()
	srv := server.NewServer(testRepoLoader{
		storer: filesystem.NewStorage(osfs.New(filepath.Join(repoDir, ".git")), cache.NewObjectLRUDefault()),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/repo.git/info/refs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("service") != "git-upload-pack" {
			http.Error(w, "unsupported service", http.StatusForbidden)
			return
		}
		ep := &transport.Endpoint{Protocol: "file", Path: "/repo.git"}
		session, err := srv.NewUploadPackSession(ep, nil)
		if err != nil {
			t.Logf("NewUploadPackSession error: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer session.Close()
		adv, err := session.AdvertisedReferencesContext(r.Context())
		if err != nil {
			t.Logf("AdvertisedReferencesContext error: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		var buf bytes.Buffer
		_ = adv.Encode(&buf)
		pkt := fmt.Sprintf("%04x# service=git-upload-pack\n0000", len("# service=git-upload-pack\n")+4)
		_, _ = w.Write([]byte(pkt))
		_, _ = w.Write(buf.Bytes())
	})
	mux.HandleFunc("/repo.git/git-upload-pack", func(w http.ResponseWriter, r *http.Request) {
		ep := &transport.Endpoint{Protocol: "file", Path: "/repo.git"}
		session, err := srv.NewUploadPackSession(ep, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer session.Close()

		var bodyReader io.ReadCloser = r.Body
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer gz.Close()
			bodyReader = gz
		}
		req := packp.NewUploadPackRequest()
		if err := req.Decode(bodyReader); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := session.UploadPack(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer resp.Close()
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_ = resp.Encode(w)
	})
	return httptest.NewServer(mux)
}

func pluginSourceForVersion(version string) string {
	return fmt.Sprintf("local plugin = require(\"plugin\")\n\nplugin.manifest { id = \"tester/demo\", name = \"Demo\", version = %q, api = \"3.0\", hosts = { \"example.com\" } }\n\nplugin.provider(\"demo\", {\n  chat = function(ctx, request, reply) reply:finish(\"stop\") end,\n})\n", version)
}

func TestGitRepoAddSyncCacheAndRollback(t *testing.T) {
	repoDir := t.TempDir()
	repo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}

	baseTime := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	commitTestFile(t, worktree, repoDir, "README.md", "# Demo Store", "add readme", baseTime)
	commitTestFile(t, worktree, repoDir, "LICENSE", "MIT", "add license", baseTime.Add(time.Minute))
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/index.json", `{"title":"Git Store","description":"Cached via git","plugins":["demo.lua"]}`, "add index", baseTime.Add(2*time.Minute))
	c1 := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.0.0"), "release 1.0.0", baseTime.Add(3*time.Minute))
	c2 := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.1.0"), "release 1.1.0", baseTime.Add(4*time.Minute))
	c3 := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.2.0"), "release 1.2.0", baseTime.Add(5*time.Minute))

	httpSrv := newGitHTTPServer(t, repoDir)
	defer httpSrv.Close()

	db := testutil.SetupTestSQLite(t)
	svc := New(db)
	svc.SetHTTPClient(httpSrv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	rec, err := svc.AddRepo(ctx, httpSrv.URL+"/repo.git")
	if err != nil {
		t.Fatalf("AddRepo git: %v", err)
	}
	if rec.Kind != RepoKindGit || rec.Title != "Git Store" || rec.SyncedAt == nil {
		t.Fatalf("unexpected repo record: %+v", rec)
	}

	versions, historySupported, err := svc.ListCachedVersions(ctx, rec.ID, "llm-router-plugins/demo.lua")
	if err != nil {
		t.Fatalf("ListCachedVersions: %v", err)
	}
	if !historySupported || len(versions) != 3 {
		t.Fatalf("expected 3 versions with historySupported=true, got %d (%v)", len(versions), historySupported)
	}
	if versions[0].Version != "1.2.0" || versions[0].CommitHash != c3 || versions[1].Version != "1.1.0" || versions[1].CommitHash != c2 || versions[2].Version != "1.0.0" || versions[2].CommitHash != c1 {
		t.Fatalf("unexpected version order: %+v", versions)
	}

	// Incremental sync with a new commit v1.3.0.
	c4 := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.3.0"), "release 1.3.0", baseTime.Add(6*time.Minute))
	if err := svc.Sync(ctx, rec.ID); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	// Stop the remote server: a fresh Service instance must still serve index,
	// docs, versions, and historical commit blobs purely from cache.db.
	httpSrv.Close()
	offlineSvc := New(db)

	doc, err := offlineSvc.GetIndex(ctx, rec.ID)
	if err != nil || doc.Title != "Git Store" || len(doc.Files) != 1 {
		t.Fatalf("offline GetIndex: %+v, err=%v", doc, err)
	}
	readme, ok, err := offlineSvc.ReadMe(ctx, rec.ID)
	if err != nil || !ok || readme != "# Demo Store" {
		t.Fatalf("offline ReadMe: %q ok=%v err=%v", readme, ok, err)
	}
	license, ok, err := offlineSvc.License(ctx, rec.ID)
	if err != nil || !ok || license != "MIT" {
		t.Fatalf("offline License: %q ok=%v err=%v", license, ok, err)
	}

	versions, _, err = offlineSvc.ListCachedVersions(ctx, rec.ID, "llm-router-plugins/demo.lua")
	if err != nil || len(versions) != 4 || versions[0].CommitHash != c4 || versions[0].Version != "1.3.0" {
		t.Fatalf("offline ListCachedVersions after incremental sync: len=%d err=%v", len(versions), err)
	}

	rolledBack, err := offlineSvc.FetchFileAtCommit(ctx, rec.ID, "llm-router-plugins/demo.lua", c1)
	if err != nil {
		t.Fatalf("FetchFileAtCommit: %v", err)
	}
	if !strings.Contains(string(rolledBack), `version = "1.0.0"`) {
		t.Fatalf("expected v1.0.0 content, got %q", string(rolledBack))
	}
}

func TestGitRepoResolveLibraryFallsBackToCommitAndAutoReindexesOnAPIChange(t *testing.T) {
	repoDir := t.TempDir()
	repo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}

	baseTime := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/index.json", `{"title":"Git Store","description":"Compat","plugins":["demo.lua"],"libraries":["helper.lua"]}`, "add index", baseTime)
	commitTestFile(t, worktree, repoDir, "llm-router-libraries/helper.lua", librarySource("1.0.0"), "library 1.0.0", baseTime.Add(time.Minute))
	c1 := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua",
		`local plugin = require("plugin")
plugin.manifest { id = "tester/demo", name = "Demo", version = "1.0.0", api = "3.0", hosts = { "example.com" }, libraries = { ["tester/helper"] = "^1.0" } }
local helper = require("tester/helper")
plugin.provider("demo", { chat = function(ctx, request, reply) reply:finish("stop") end })
`, "release 1.0.0", baseTime.Add(2*time.Minute))

	// Move HEAD to a future API 4.0 library and plugin.
	commitTestFile(t, worktree, repoDir, "llm-router-libraries/helper.lua",
		`local library = require("library")
library.manifest { id = "tester/helper", version = "2.0.0", api = "4.0" }
return {}
`, "library 2.0.0 for api 4.0", baseTime.Add(3*time.Minute))
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua",
		`-- future API 4.0 format without plugin.manifest`, "future plugin", baseTime.Add(4*time.Minute))

	httpSrv := newGitHTTPServer(t, repoDir)
	defer httpSrv.Close()

	database := testutil.SetupTestSQLite(t)
	svc := New(database)
	svc.SetHTTPClient(httpSrv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	rec, err := svc.AddRepo(ctx, httpSrv.URL+"/repo.git")
	if err != nil {
		t.Fatalf("AddRepo: %v", err)
	}
	httpSrv.Close()

	// Resolving library for c1 must succeed using c1's tree even though HEAD is API 4.0.
	versionRange, err := luaplugin.ParseVersionRange("^1.0")
	if err != nil {
		t.Fatalf("ParseVersionRange: %v", err)
	}
	resolved, err := svc.ResolveLibrary(ctx, luaplugin.PluginOrigin{RepoID: rec.ID, Path: "llm-router-plugins/demo.lua", Commit: c1}, "tester/helper", versionRange)
	if err != nil {
		t.Fatalf("ResolveLibrary at c1: %v", err)
	}
	if resolved.Version != "1.0.0" {
		t.Fatalf("resolved version = %q, want 1.0.0", resolved.Version)
	}

	// Simulate stale cache indexed by an older router plugin API and corrupt the version row.
	if _, err := query.Update[record.PluginRepoSyncState](ctx, database.Cache, "indexed_router_api", "2.4.0", clause.Eq{Column: "repo_id", Value: rec.ID}); err != nil {
		t.Fatalf("mark stale indexed_router_api: %v", err)
	}
	if _, err := query.Update[record.PluginRepoVersion](ctx, database.Cache, "parse_error", "stale error", clause.Eq{Column: "repo_id", Value: rec.ID}, clause.Eq{Column: "commit_hash", Value: c1}); err != nil {
		t.Fatalf("poison cached row: %v", err)
	}

	// Reading versions offline must reindex locally from cached git objects.
	versions, _, err := svc.ListCachedVersions(ctx, rec.ID, "llm-router-plugins/demo.lua")
	if err != nil {
		t.Fatalf("ListCachedVersions after API bump: %v", err)
	}
	var foundC1 *RepoVersion
	for i := range versions {
		if versions[i].CommitHash == c1 {
			foundC1 = &versions[i]
		}
	}
	if foundC1 == nil || foundC1.Error != "" || foundC1.Version != "1.0.0" {
		t.Fatalf("expected c1 to be reindexed cleanly offline, got %+v", foundC1)
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, database.Cache, clause.Eq{Column: "repo_id", Value: rec.ID})
	if err != nil || state.IndexedRouterAPI != luaplugin.PluginAPIVersion.String() {
		t.Fatalf("expected indexed_router_api = %q, got %q (err=%v)", luaplugin.PluginAPIVersion.String(), state.IndexedRouterAPI, err)
	}
}

func TestGitRepoListCachedVersionsSkipsDuplicateVersions(t *testing.T) {
	repoDir := t.TempDir()
	repo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}

	baseTime := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/index.json", `{"title":"Git Store","description":"Dedup","plugins":["demo.lua"]}`, "add index", baseTime)
	v1Commit := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.0.0"), "release 1.0.0", baseTime.Add(time.Minute))
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("2.0")+"\n-- edit 1\n", "release 2.0", baseTime.Add(2*time.Minute))
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("2.0.0")+"\n-- edit 2\n", "fix 2.0.0", baseTime.Add(3*time.Minute))
	latestV2Commit := commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("2.0.0")+"\n-- edit 3\n", "polish 2.0.0", baseTime.Add(4*time.Minute))

	httpSrv := newGitHTTPServer(t, repoDir)
	defer httpSrv.Close()

	database := testutil.SetupTestSQLite(t)
	service := New(database)
	service.SetHTTPClient(httpSrv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	repositoryRecord, err := service.AddRepo(ctx, httpSrv.URL+"/repo.git")
	if err != nil {
		t.Fatalf("AddRepo: %v", err)
	}

	versions, historySupported, err := service.ListCachedVersions(ctx, repositoryRecord.ID, "llm-router-plugins/demo.lua")
	if err != nil {
		t.Fatalf("ListCachedVersions: %v", err)
	}
	if !historySupported {
		t.Fatalf("expected historySupported=true")
	}
	if len(versions) != 2 {
		t.Fatalf("expected 2 deduplicated versions, got %d: %+v", len(versions), versions)
	}
	if versions[0].Version != "2.0.0" || versions[0].CommitHash != latestV2Commit {
		t.Fatalf("expected latest v2.0.0 commit %s first, got %+v", latestV2Commit, versions[0])
	}
	if versions[1].Version != "1.0.0" || versions[1].CommitHash != v1Commit {
		t.Fatalf("expected v1.0.0 commit %s second, got %+v", v1Commit, versions[1])
	}
}

func TestEnsureSyncedSingleflightsConcurrentCallers(t *testing.T) {
	repoDir := t.TempDir()
	repo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("init git repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	baseTime := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/index.json", `{"title":"Git Store","plugins":["demo.lua"]}`, "add index", baseTime)
	commitTestFile(t, worktree, repoDir, "llm-router-plugins/demo.lua", pluginSourceForVersion("1.0.0"), "release 1.0.0", baseTime.Add(time.Minute))

	inner := newGitHTTPServer(t, repoDir)
	defer inner.Close()

	var infoRefsCalls atomic.Int32
	countingServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasSuffix(request.URL.Path, "/info/refs") {
			infoRefsCalls.Add(1)
			// Keep the first sync in flight long enough for every goroutine to join it.
			time.Sleep(150 * time.Millisecond)
		}
		inner.Config.Handler.ServeHTTP(writer, request)
	}))
	defer countingServer.Close()

	database := testutil.SetupTestSQLite(t)
	service := New(database)
	service.SetHTTPClient(countingServer.Client())

	repoURL := countingServer.URL + "/repo.git"
	repoRecord := &RepoRecord{
		ID:        repositoryIDForGit(repoURL),
		Kind:      RepoKindGit,
		SourceURL: repoURL,
		AddedAt:   time.Now(),
	}
	if err := service.putRecord(repoRecord); err != nil {
		t.Fatalf("putRecord: %v", err)
	}

	const callers = 12
	var waitGroup sync.WaitGroup
	errs := make(chan error, callers)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for index := range callers {
		waitGroup.Add(1)
		go func(i int) {
			defer waitGroup.Done()
			if i == 0 {
				_, err := service.GetIndex(ctx, repoRecord.ID)
				errs <- err
				return
			}
			_, _, err := service.ListCachedVersions(ctx, repoRecord.ID, "llm-router-plugins/demo.lua")
			errs <- err
		}(index)
	}
	waitGroup.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent read failed: %v", err)
		}
	}
	if got := infoRefsCalls.Load(); got != 1 {
		t.Fatalf("info/refs called %d times across %d concurrent callers, want 1", got, callers)
	}
}

func TestSyncTimeoutAndAtomicRollbackOnFailure(t *testing.T) {
	var hits atomic.Int32
	stalled := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		<-request.Context().Done()
	}))
	defer stalled.Close()

	database := testutil.SetupTestSQLite(t)
	service := New(database)
	service.SetHTTPClient(stalled.Client())
	service.syncTimeout = 250 * time.Millisecond

	repoURL := stalled.URL + "/repo"
	repoRecord := &RepoRecord{
		ID:        repositoryIDForGit(repoURL),
		Kind:      RepoKindGit,
		SourceURL: repoURL,
		AddedAt:   time.Now(),
	}
	if err := service.putRecord(repoRecord); err != nil {
		t.Fatalf("putRecord: %v", err)
	}

	const callers = 6
	var waitGroup sync.WaitGroup
	errs := make(chan error, callers)
	start := time.Now()
	for range callers {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			_, err := service.GetIndex(context.Background(), repoRecord.ID)
			errs <- err
		}()
	}
	waitGroup.Wait()
	close(errs)
	for err := range errs {
		if err == nil {
			t.Fatal("expected timeout error from stalled git server")
		}
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stalled sync took %v, expected bounded timeout", elapsed)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("stalled server hit %d times, want 1 (no .git retry and no stampede)", got)
	}

	objectCount, err := query.Count[record.PluginRepoGitObject](context.Background(), database.Cache, clause.Eq{Column: "repo_id", Value: repoRecord.ID})
	if err != nil {
		t.Fatalf("count git objects: %v", err)
	}
	refCount, err := query.Count[record.PluginRepoGitRef](context.Background(), database.Cache, clause.Eq{Column: "repo_id", Value: repoRecord.ID})
	if err != nil {
		t.Fatalf("count git refs: %v", err)
	}
	if objectCount != 0 || refCount != 0 {
		t.Fatalf("failed sync left partial git state: objects=%d refs=%d", objectCount, refCount)
	}
}
