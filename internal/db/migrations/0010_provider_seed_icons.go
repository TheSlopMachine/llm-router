// Provider seed icons owns migration version 9 of the durable database.
//
// Seeded provider rows (UI-readonly) held a copy of the icon declared by
// their plugin type. The copy never followed plugin updates, so the icon now
// resolves from the plugin type at read time and seeded rows keep none.
package migrations

import (
	"context"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func upProviderSeedIcons(transaction *gorm.DB) error {
	_, err := query.Update[providerInstanceSnapshot](context.Background(), transaction, "icon_url", "", clause.Eq{Column: "is_ui_readonly", Value: true})
	if err != nil {
		return fmt.Errorf("clear seeded provider icons: %w", err)
	}
	return nil
}
