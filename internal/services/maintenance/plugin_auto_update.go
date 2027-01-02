package maintenance

import (
	"context"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
)

// pluginAutoUpdateInterval spaces automatic store refreshes and updates.
const pluginAutoUpdateInterval = 6 * time.Hour

// PluginAutoUpdateSource is the pluginrepo surface the auto-updater uses.
type PluginAutoUpdateSource interface {
	SyncAll(ctx context.Context) map[string]error
	LatestCompatible(
		ctx context.Context,
		repoID, path string,
		resolvePermissions func(context.Context, luaplugin.PluginOrigin, luaplugin.Permissions) (luaplugin.Permissions, error),
	) (pluginrepo.RepoVersion, error)
	FetchFileAtCommit(ctx context.Context, id, path, commit string) ([]byte, error)
}

// PluginAutoUpdateStore is the luaplugin surface the auto-updater uses.
type PluginAutoUpdateStore interface {
	ListSQLite(ctx context.Context) ([]*luaplugin.PluginRecord, error)
	ResolvePermissions(ctx context.Context, origin luaplugin.PluginOrigin, requested luaplugin.Permissions) (luaplugin.Permissions, error)
	LibraryUpdates(ctx context.Context, pluginRecord *luaplugin.PluginRecord) ([]luaplugin.LibraryUpdate, error)
	Preview(ctx context.Context, request luaplugin.InstallRequest) (*luaplugin.Preview, error)
	Install(ctx context.Context, request luaplugin.InstallRequest) (*luaplugin.PluginRecord, error)
}

var (
	_ PluginAutoUpdateSource = (*pluginrepo.Service)(nil)
	_ PluginAutoUpdateStore  = (*luaplugin.Service)(nil)
)

// SetPluginAutoUpdater wires automatic repository plugin updates into the
// maintenance loop. Passing nil dependencies disables the pass.
func (s *GormService) SetPluginAutoUpdater(
	enabled func(ctx context.Context) (bool, error),
	repositories PluginAutoUpdateSource,
	plugins PluginAutoUpdateStore,
) {
	s.mutex.Lock()
	s.pluginAutoUpdateEnabled = enabled
	s.pluginAutoUpdateRepositories = repositories
	s.pluginAutoUpdatePlugins = plugins
	s.mutex.Unlock()
}

// ResetPluginAutoUpdate clears the cooldown so the next maintenance tick
// checks for updates immediately after the operator enables the setting.
func (s *GormService) ResetPluginAutoUpdate() {
	s.mutex.Lock()
	s.lastPluginAutoUpdate = time.Time{}
	s.mutex.Unlock()
}

func (s *GormService) claimPluginAutoUpdate(now time.Time) (func(context.Context) (bool, error), PluginAutoUpdateSource, PluginAutoUpdateStore, bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.pluginAutoUpdateEnabled == nil || s.pluginAutoUpdateRepositories == nil || s.pluginAutoUpdatePlugins == nil {
		return nil, nil, nil, false
	}
	if s.pluginAutoUpdateRunning {
		return nil, nil, nil, false
	}
	if !s.lastPluginAutoUpdate.IsZero() && now.Sub(s.lastPluginAutoUpdate) < pluginAutoUpdateInterval {
		return nil, nil, nil, false
	}
	s.pluginAutoUpdateRunning = true
	return s.pluginAutoUpdateEnabled, s.pluginAutoUpdateRepositories, s.pluginAutoUpdatePlugins, true
}

func (s *GormService) finishPluginAutoUpdate(now time.Time, ran bool) {
	s.mutex.Lock()
	s.pluginAutoUpdateRunning = false
	if ran {
		s.lastPluginAutoUpdate = now
	}
	s.mutex.Unlock()
}

// runPluginAutoUpdate syncs repositories and installs compatible updates that
// do not widen permissions. Updates that widen permissions or downgrade stay
// in the Updates tab for operator confirmation.
func (s *GormService) runPluginAutoUpdate(ctx context.Context, now time.Time) {
	enabled, repositories, plugins, claimed := s.claimPluginAutoUpdate(now)
	if !claimed {
		return
	}
	ran := false
	defer func() {
		s.finishPluginAutoUpdate(now, ran)
	}()

	isEnabled, err := enabled(ctx)
	if err != nil {
		s.logWarn("Plugin auto-update setting read fails", "error", err)
		return
	}
	if !isEnabled {
		return
	}
	ran = true

	syncErrors := repositories.SyncAll(ctx)
	for repositoryID, syncErr := range syncErrors {
		if syncErr != nil {
			s.logWarn("Plugin auto-update repository sync fails", "repository_id", repositoryID, "error", syncErr)
		}
	}
	if ctx.Err() != nil {
		return
	}

	installed, err := plugins.ListSQLite(ctx)
	if err != nil {
		s.logWarn("Plugin auto-update list plugins fails", "error", err)
		return
	}
	for _, record := range installed {
		if ctx.Err() != nil {
			return
		}
		if record == nil || record.Origin.Manual || record.Origin.RepoID == "" || record.Origin.Path == "" {
			continue
		}
		target, err := repositories.LatestCompatible(ctx, record.Origin.RepoID, record.Origin.Path, plugins.ResolvePermissions)
		if err != nil {
			s.logWarn("Plugin auto-update version check fails", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "error", err)
			continue
		}
		available, _, err := pluginrepo.NeedsUpdate(ctx, record, target, plugins.LibraryUpdates)
		if err != nil {
			s.logWarn("Plugin auto-update comparison fails", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "error", err)
			continue
		}
		if !available {
			continue
		}
		source, err := repositories.FetchFileAtCommit(ctx, record.Origin.RepoID, record.Origin.Path, target.CommitHash)
		if err != nil {
			s.logWarn("Plugin auto-update fetch fails", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "error", err)
			continue
		}
		request := luaplugin.InstallRequest{
			Source: source,
			Origin: luaplugin.PluginOrigin{
				RepoID: record.Origin.RepoID,
				Path:   record.Origin.Path,
				Commit: target.CommitHash,
			},
		}
		preview, err := plugins.Preview(ctx, request)
		if err != nil {
			s.logWarn("Plugin auto-update preview fails", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "error", err)
			continue
		}
		if preview.Widens {
			s.logWarn("Plugin auto-update skipped due to widened permissions", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "version", preview.Manifest.Version)
			continue
		}
		if preview.Downgrade {
			s.logWarn("Plugin auto-update skipped due to downgrade", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "version", preview.Manifest.Version)
			continue
		}
		updated, err := plugins.Install(ctx, request)
		if err != nil {
			s.logWarn("Plugin auto-update install fails", "plugin_id", record.ID, "repository_id", record.Origin.RepoID, "error", err)
			continue
		}
		s.logInfo("Plugin auto-updated", "plugin_id", updated.ID, "repository_id", record.Origin.RepoID, "version", updated.Version)
	}
}
