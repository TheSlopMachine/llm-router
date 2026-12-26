// Cache plugin API 3 ids own migration version 22 of the cache database.
//
// Durable version 25 (plugin_api_three_ids) rewrote installed plugin ids to
// lowercase in the durable database. Version 22 applies the same id rewrite to
// TTL plugin_storage rows in the cache file so upgraded plugins keep their
// cached entries and no stale mixed-case rows remain.
package migrations

import (
	"context"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func upCachePluginAPIThreeIDs(transaction *gorm.DB) error {
	ctx := context.Background()
	rows, err := query.Find[cachePluginStorage](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load cache plugin storage: %w", err)
	}
	for _, row := range rows {
		newID := pluginThreeID(row.PluginID)
		if newID == "" || newID == row.PluginID {
			continue
		}
		moved := row
		moved.PluginID = newID
		if err := query.Create(ctx, transaction, &moved, clause.OnConflict{DoNothing: true}); err != nil {
			return fmt.Errorf("move cache plugin storage %q to %q: %w", row.PluginID, newID, err)
		}
		if _, err := query.Delete[cachePluginStorage](
			ctx,
			transaction,
			clause.Eq{Column: "plugin_id", Value: row.PluginID},
			clause.Eq{Column: "scope", Value: row.Scope},
			clause.Eq{Column: "key", Value: row.Key},
		); err != nil {
			return fmt.Errorf("delete old cache plugin storage %q: %w", row.PluginID, err)
		}
	}
	return nil
}
