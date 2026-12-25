// Plugin repository indexed API owns migration version 21 of the cache file.
//
// Version 21 records which router plugin API version parsed each repository's
// cached plugin_repo_versions rows. When the router upgrades to a newer plugin
// API, previously incompatible or unparseable commits reindex automatically
// from the local cache without a manual migration.
package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

type cachePluginRepoIndexedAPI struct {
	RepoID           string `gorm:"primaryKey"`
	IndexedRouterAPI string `gorm:"not null;default:''"`
}

// TableName pins the plugin_repo_sync_states table name.
func (cachePluginRepoIndexedAPI) TableName() string {
	return "plugin_repo_sync_states"
}

func upCachePluginRepoIndexedAPI(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&cachePluginRepoIndexedAPI{}, "IndexedRouterAPI") {
		if err := migrator.AddColumn(&cachePluginRepoIndexedAPI{}, "IndexedRouterAPI"); err != nil {
			return fmt.Errorf("add plugin_repo_sync_states indexed_router_api: %w", err)
		}
	}
	return nil
}
