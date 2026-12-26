// Deduplicate virtual members owns migration version 31 of the durable database.
//
// Version 22 (pooled_network) rewrote "network:<slug>/<provider>/<model>"
// virtual model members to "<provider>/<model>" without deduplicating against
// existing local members or compacting gaps after deleted malformed members.
// Version 31 removes duplicate (provider_id, model_name) entries per virtual
// model while preserving first-seen priority order, and compacts positions to
// contiguous zero-based indices so every migrated virtual model stays valid.
package migrations

import (
	"context"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func upDeduplicateVirtualMembers(transaction *gorm.DB) error {
	ctx := context.Background()
	order := clause.OrderBy{
		Columns: []clause.OrderByColumn{
			{Column: clause.Column{Name: "virtual_model_id"}},
			{Column: clause.Column{Name: "position"}},
		},
	}
	members, err := query.Find[virtualModelMemberSnapshot](ctx, transaction, order)
	if err != nil {
		return fmt.Errorf("read virtual model members: %w", err)
	}
	if len(members) == 0 {
		return nil
	}

	type memberIdentity struct {
		providerID string
		modelName  string
	}

	grouped := map[string][]virtualModelMemberSnapshot{}
	modelOrder := make([]string, 0)
	for _, member := range members {
		if _, exists := grouped[member.VirtualModelID]; !exists {
			modelOrder = append(modelOrder, member.VirtualModelID)
		}
		grouped[member.VirtualModelID] = append(grouped[member.VirtualModelID], member)
	}

	for _, virtualModelID := range modelOrder {
		existing := grouped[virtualModelID]
		seen := make(map[memberIdentity]bool, len(existing))
		deduplicated := make([]virtualModelMemberSnapshot, 0, len(existing))
		changed := false
		for _, member := range existing {
			identity := memberIdentity{providerID: member.ProviderID, modelName: member.ModelName}
			if seen[identity] {
				changed = true
				continue
			}
			seen[identity] = true
			nextPosition := len(deduplicated)
			if member.Position != nextPosition {
				changed = true
			}
			member.Position = nextPosition
			deduplicated = append(deduplicated, member)
		}
		if !changed {
			continue
		}
		if _, err := query.Delete[virtualModelMemberSnapshot](ctx, transaction, clause.Eq{Column: "virtual_model_id", Value: virtualModelID}); err != nil {
			return fmt.Errorf("clear virtual model members of %q: %w", virtualModelID, err)
		}
		if len(deduplicated) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &deduplicated, 500); err != nil {
				return fmt.Errorf("write deduplicated virtual model members of %q: %w", virtualModelID, err)
			}
		}
	}
	return nil
}
