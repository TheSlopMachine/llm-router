// Plugin repository reindex owns migration version 20 of the cache file.
//
// Version 20 drops the parsed plugin versions: rows written before it hold
// permissions without the library ranges. The next read of a repository
// parses its versions again.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

func upCacheReindexPluginRepos(transaction *gorm.DB) error {
	everything := transaction.Session(&gorm.Session{AllowGlobalUpdate: true})
	if err := everything.Delete(&cachePluginRepoVersion{}).Error; err != nil {
		return fmt.Errorf("clear plugin_repo_versions: %w", err)
	}
	if err := everything.Model(&cachePluginRepoSyncState{}).Update("synced_at", nil).Error; err != nil {
		return fmt.Errorf("reset plugin_repo_sync_states: %w", err)
	}
	return nil
}
