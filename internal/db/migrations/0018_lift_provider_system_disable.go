// Lift provider system disable owns migration version 17 of the durable
// database.
//
// The removed database doctor disabled providers whose type had no backend
// and marked them disabled_by "system". Nothing sets that cause any more:
// startup deletes providers without a backend. Version 17 enables the
// providers the doctor disabled, so the ones whose plugin came back serve
// again. Admin disables stay.
package migrations

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func upLiftProviderSystemDisable(transaction *gorm.DB) error {
	ctx := context.Background()
	rows, err := query.Find[providerInstanceSnapshot](ctx, transaction, clause.Eq{Column: "disabled_by", Value: "system"})
	if err != nil {
		return fmt.Errorf("read system-disabled providers: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for index := range rows {
		rows[index].Disabled = false
		rows[index].DisabledBy = ""
		rows[index].DisabledReason = ""
		rows[index].DisabledAt = nil
		rows[index].UpdatedAt = now
	}
	if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		return fmt.Errorf("enable system-disabled providers: %w", err)
	}
	return nil
}
