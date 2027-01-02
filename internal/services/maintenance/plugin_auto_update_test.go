package maintenance

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
)

type stubAutoUpdateRepos struct {
	syncCalls int
	versions  map[string]pluginrepo.RepoVersion
	sources   map[string][]byte
}

func (s *stubAutoUpdateRepos) SyncAll(context.Context) map[string]error {
	s.syncCalls++
	return map[string]error{}
}

func (s *stubAutoUpdateRepos) LatestCompatible(
	_ context.Context,
	repoID, path string,
	_ func(context.Context, luaplugin.PluginOrigin, luaplugin.Permissions) (luaplugin.Permissions, error),
) (pluginrepo.RepoVersion, error) {
	return s.versions[repoID+":"+path], nil
}

func (s *stubAutoUpdateRepos) FetchFileAtCommit(_ context.Context, id, path, commit string) ([]byte, error) {
	return s.sources[id+":"+path+"@"+commit], nil
}

type stubAutoUpdatePlugins struct {
	records   []*luaplugin.PluginRecord
	previews  map[string]*luaplugin.Preview
	installed []luaplugin.InstallRequest
}

func (s *stubAutoUpdatePlugins) ListSQLite(context.Context) ([]*luaplugin.PluginRecord, error) {
	return s.records, nil
}

func (s *stubAutoUpdatePlugins) ResolvePermissions(_ context.Context, _ luaplugin.PluginOrigin, requested luaplugin.Permissions) (luaplugin.Permissions, error) {
	return requested, nil
}

func (s *stubAutoUpdatePlugins) LibraryUpdates(context.Context, *luaplugin.PluginRecord) ([]luaplugin.LibraryUpdate, error) {
	return []luaplugin.LibraryUpdate{}, nil
}

func (s *stubAutoUpdatePlugins) Preview(_ context.Context, request luaplugin.InstallRequest) (*luaplugin.Preview, error) {
	return s.previews[request.Origin.Commit], nil
}

func (s *stubAutoUpdatePlugins) Install(_ context.Context, request luaplugin.InstallRequest) (*luaplugin.PluginRecord, error) {
	s.installed = append(s.installed, request)
	return &luaplugin.PluginRecord{ID: s.previews[request.Origin.Commit].Manifest.ID, Version: s.previews[request.Origin.Commit].Manifest.Version}, nil
}

func TestPluginAutoUpdateInstallsSafeUpdatesOnly(t *testing.T) {
	ctx := context.Background()
	service := NewGormService(nil, nil, nil)
	safe := &luaplugin.PluginRecord{
		ID: "author/safe", Version: "1.0.0", PluginAPI: luaplugin.PluginAPIVersion.String(),
		Descriptor: &luaplugin.Descriptor{},
		Origin:     luaplugin.PluginOrigin{RepoID: "repo", Path: "safe.lua", Commit: "old-safe"},
	}
	widening := &luaplugin.PluginRecord{
		ID: "author/wide", Version: "1.0.0", PluginAPI: luaplugin.PluginAPIVersion.String(),
		Descriptor: &luaplugin.Descriptor{},
		Origin:     luaplugin.PluginOrigin{RepoID: "repo", Path: "wide.lua", Commit: "old-wide"},
	}
	downgrade := &luaplugin.PluginRecord{
		ID: "author/down", Version: "1.0.0", PluginAPI: luaplugin.PluginAPIVersion.String(),
		Descriptor: &luaplugin.Descriptor{},
		Origin:     luaplugin.PluginOrigin{RepoID: "repo", Path: "down.lua", Commit: "old-down"},
	}
	manual := &luaplugin.PluginRecord{
		ID: "author/manual", Version: "1.0.0", PluginAPI: luaplugin.PluginAPIVersion.String(),
		Descriptor: &luaplugin.Descriptor{},
		Origin:     luaplugin.PluginOrigin{Manual: true},
	}
	repos := &stubAutoUpdateRepos{
		versions: map[string]pluginrepo.RepoVersion{
			"repo:safe.lua": {RepoID: "repo", Path: "safe.lua", Version: "1.1.0", CommitHash: "new-safe", Compatibility: &luaplugin.APICompatibility{Compatible: true}},
			"repo:wide.lua": {RepoID: "repo", Path: "wide.lua", Version: "1.1.0", CommitHash: "new-wide", Compatibility: &luaplugin.APICompatibility{Compatible: true}},
			"repo:down.lua": {RepoID: "repo", Path: "down.lua", Version: "1.1.0", CommitHash: "new-down", Compatibility: &luaplugin.APICompatibility{Compatible: true}},
		},
		sources: map[string][]byte{
			"repo:safe.lua@new-safe": []byte("-- safe"),
			"repo:wide.lua@new-wide": []byte("-- wide"),
			"repo:down.lua@new-down": []byte("-- down"),
		},
	}
	plugins := &stubAutoUpdatePlugins{
		records: []*luaplugin.PluginRecord{safe, widening, downgrade, manual},
		previews: map[string]*luaplugin.Preview{
			"new-safe": {Manifest: &luaplugin.Manifest{ID: "author/safe", Version: "1.1.0"}, Widens: false},
			"new-wide": {Manifest: &luaplugin.Manifest{ID: "author/wide", Version: "1.1.0"}, Widens: true},
			"new-down": {Manifest: &luaplugin.Manifest{ID: "author/down", Version: "0.9.0"}, Downgrade: true},
		},
	}

	enabled := false
	service.SetPluginAutoUpdater(func(context.Context) (bool, error) { return enabled, nil }, repos, plugins)
	now := time.Now().UTC()

	service.runPluginAutoUpdate(ctx, now)
	if repos.syncCalls != 0 || len(plugins.installed) != 0 {
		t.Fatalf("disabled updater ran: syncCalls=%d installed=%d", repos.syncCalls, len(plugins.installed))
	}

	enabled = true
	service.runPluginAutoUpdate(ctx, now)
	if repos.syncCalls != 1 {
		t.Fatalf("syncCalls = %d, want 1", repos.syncCalls)
	}
	if len(plugins.installed) != 1 || plugins.installed[0].Origin.Commit != "new-safe" {
		t.Fatalf("installed = %+v, want only new-safe", plugins.installed)
	}

	// Within the cooldown interval, another tick skips syncing.
	service.runPluginAutoUpdate(ctx, now.Add(time.Minute))
	if repos.syncCalls != 1 {
		t.Fatalf("cooldown ignored: syncCalls = %d, want 1", repos.syncCalls)
	}

	// Resetting cooldown lets the next tick run immediately.
	service.ResetPluginAutoUpdate()
	service.runPluginAutoUpdate(ctx, now.Add(2*time.Minute))
	if repos.syncCalls != 2 {
		t.Fatalf("reset ignored: syncCalls = %d, want 2", repos.syncCalls)
	}
}
