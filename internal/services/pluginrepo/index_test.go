package pluginrepo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestCanonicalGitURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://github.com/o/r", "https://github.com/o/r"},
		{"https://github.com/o/r/", "https://github.com/o/r"},
		{"HTTPS://GitHub.COM/o/r/", "https://github.com/o/r"},
		{"https://git.example.com/team/plugins.git?foo=1#bar", "https://git.example.com/team/plugins.git"},
	}
	for _, tc := range cases {
		got, err := canonicalGitURL(tc.in)
		if err != nil {
			t.Errorf("canonicalGitURL(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("canonicalGitURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, in := range []string{"", "not a url", "ftp://example.com/repo"} {
		if _, err := canonicalGitURL(in); err == nil {
			t.Errorf("canonicalGitURL(%q): expected error", in)
		}
	}
}

func TestCanonicalIDAndSameIdentity(t *testing.T) {
	builtin := &RepoRecord{
		ID:        repositoryIDForGit(BuiltinRepos[0].Source),
		Kind:      RepoKindGit,
		SourceURL: BuiltinRepos[0].Source,
	}
	trailingGit := &RepoRecord{
		ID:        "git/old-id",
		Kind:      RepoKindGit,
		SourceURL: "HTTPS://github.com/theslopmachine/llm-router-store.git/",
	}
	legacyIndexWithSource := &RepoRecord{
		ID:        "index/legacy-official",
		Kind:      RepoKindIndex,
		SourceURL: BuiltinRepos[0].Source + "/",
		IndexURL:  "https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json",
	}
	legacyIndexRawOnly := &RepoRecord{
		ID:       "index/legacy-raw-only",
		Kind:     RepoKindIndex,
		IndexURL: "https://raw.githubusercontent.com/TheSlopMachine/llm-router-store/main/llm-router-plugins/index.json",
	}
	other := &RepoRecord{
		ID:        repositoryIDForIndex("https://example.com/store/index.json"),
		Kind:      RepoKindIndex,
		IndexURL:  "https://example.com/store/index.json",
		SourceURL: "https://example.com/store",
	}
	for name, candidate := range map[string]*RepoRecord{
		"trailing slash and .git":  trailingGit,
		"legacy index with source": legacyIndexWithSource,
		"legacy index raw only":    legacyIndexRawOnly,
	} {
		if got := CanonicalID(candidate); got != builtin.ID {
			t.Errorf("%s: CanonicalID = %q, want %q", name, got, builtin.ID)
		}
		if !SameIdentity(builtin, candidate) {
			t.Errorf("%s: SameIdentity returned false", name)
		}
	}
	if SameIdentity(builtin, other) {
		t.Error("SameIdentity matched unrelated repository")
	}
}

func TestRepositoryIDForIndexStable(t *testing.T) {
	a := repositoryIDForIndex("https://example.com/files/index.json")
	b := repositoryIDForIndex("https://example.com/files/index.json")
	if a != b || !strings.HasPrefix(a, "index/") {
		t.Fatalf("unstable id: %q %q", a, b)
	}
	c := repositoryIDForIndex("https://example.com/other/index.json")
	if a == c {
		t.Fatalf("colliding ids: %q", a)
	}
}

func newIndexTestServer() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/index.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"Test store","description":"Test plugins","plugins":["a.lua","b.txt","sub/c.lua"," a.lua ",""]}`))
	})
	mux.HandleFunc("/files/a.lua", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("-- plugin a"))
	})
	mux.HandleFunc("/files/README.md", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("# dir readme"))
	})
	mux.HandleFunc("/README.md", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("# parent readme"))
	})
	mux.HandleFunc("/LICENSE", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("parent license"))
	})
	return httptest.NewServer(mux)
}

func TestIndexProvider(t *testing.T) {
	server := newIndexTestServer()
	defer server.Close()
	provider := &indexProvider{client: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	repositoryRef := RepoRef{ID: "index/test", IndexURL: server.URL + "/files/index.json"}

	files, _, err := provider.listWithIndex(ctx, repositoryRef)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(files) != 1 || files[0].Path != "llm-router-plugins/a.lua" {
		t.Fatalf("files: %+v", files)
	}
	if files[0].URL != server.URL+"/files/a.lua" {
		t.Fatalf("url: %q", files[0].URL)
	}

	body, err := provider.FetchFile(ctx, repositoryRef, "llm-router-plugins/a.lua")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if string(body) != "-- plugin a" {
		t.Fatalf("body: %q", body)
	}
	if _, err := provider.FetchFile(ctx, repositoryRef, "other/a.lua"); err == nil {
		t.Fatalf("expected error for path outside llm-router-plugins/")
	}
	if _, err := provider.FetchFile(ctx, repositoryRef, "llm-router-plugins/missing.lua"); err == nil {
		t.Fatalf("expected error for file missing from index")
	}

	content, ok, err := provider.ReadMe(ctx, repositoryRef)
	if err != nil || !ok || content != "# dir readme" {
		t.Fatalf("readme: %q %v %v", content, ok, err)
	}
	content, ok, err = provider.License(ctx, repositoryRef)
	if err != nil || !ok || content != "parent license" {
		t.Fatalf("license: %q %v %v", content, ok, err)
	}
}

func TestGetIndex(t *testing.T) {
	server := newIndexTestServer()
	defer server.Close()
	service := New(testutil.SetupTestSQLite(t))
	service.index.client = server.Client()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	record, err := service.AddRepo(ctx, server.URL+"/files/index.json")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	indexDocument, err := service.GetIndex(ctx, record.ID)
	if err != nil {
		t.Fatalf("get index: %v", err)
	}
	if indexDocument.Title != "Test store" || indexDocument.Description != "Test plugins" {
		t.Fatalf("doc: %+v", indexDocument)
	}
	if len(indexDocument.Files) != 1 || indexDocument.Files[0].Path != "llm-router-plugins/a.lua" {
		t.Fatalf("files: %+v", indexDocument.Files)
	}
}

func TestAddRepoDirectIndex(t *testing.T) {
	server := newIndexTestServer()
	defer server.Close()
	service := New(testutil.SetupTestSQLite(t))
	service.index.client = server.Client()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	raw := server.URL + "/files/index.json"
	record, err := service.AddRepo(ctx, raw)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if record.Kind != "index" || record.IndexURL != raw || record.SourceURL != raw {
		t.Fatalf("record: %+v", record)
	}
	if record.Title != "Test store" || record.Description != "Test plugins" {
		t.Fatalf("snapshot: %+v", record)
	}
	again, err := service.AddRepo(ctx, raw)
	if err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if again.ID != record.ID {
		t.Fatalf("re-add changed id: %q -> %q", record.ID, again.ID)
	}
	if _, err := service.AddRepo(ctx, server.URL+"/files/plugins.json"); err == nil {
		t.Fatalf("expected error for non-index url on unknown host")
	}
}
