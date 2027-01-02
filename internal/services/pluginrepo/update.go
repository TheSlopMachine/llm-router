package pluginrepo

import (
	"context"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// NeedsUpdate reports whether target updates an installed plugin: replacing
// an incompatible installed plugin with a compatible version, upgrading to a
// newer plugin version, moving to a newer commit of the same version, or
// locking newer shared libraries for the same commit.
func NeedsUpdate(
	ctx context.Context,
	installed *luaplugin.PluginRecord,
	target RepoVersion,
	libraryUpdates func(context.Context, *luaplugin.PluginRecord) ([]luaplugin.LibraryUpdate, error),
) (bool, []luaplugin.LibraryUpdate, error) {
	none := []luaplugin.LibraryUpdate{}
	if target.Error != "" || target.Compatibility == nil || !target.Compatibility.Compatible {
		return false, none, nil
	}
	if installed.Descriptor == nil || luaplugin.CheckAPI(installed.PluginAPI) != nil {
		return true, none, nil
	}
	comparison, err := luaplugin.CompareVersions(target.Version, installed.Version)
	if err != nil {
		return false, none, err
	}
	if comparison != 0 || installed.Origin.Manual || installed.Origin.RepoID != target.RepoID {
		return comparison > 0, none, nil
	}
	if installed.Origin.Commit != "" && target.CommitHash != "" && installed.Origin.Commit != target.CommitHash {
		return true, none, nil
	}
	if libraryUpdates == nil {
		return false, none, nil
	}
	candidate := installed
	if installed.Origin.Commit == "" && target.CommitHash != "" {
		copied := *installed
		copied.Origin.Commit = target.CommitHash
		candidate = &copied
	}
	libraries, err := libraryUpdates(ctx, candidate)
	if err != nil {
		return false, none, err
	}
	return len(libraries) > 0, libraries, nil
}
