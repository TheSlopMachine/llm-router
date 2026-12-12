// Pooled network owns migration version 22 of the durable database.
//
// Router networks no longer have a provider row per network
// ("network:<slug>"). Peer capacity joins the provider id it belongs to,
// so "network:<slug>/<provider>/<model>" becomes "<provider>/<model>".
// Version 22 rewrites the token model rules, virtual model members and
// model overrides that name a network model, creates a network-backed row
// (type "network") for every provider id they name that has no row, and
// deletes the "network:<slug>" rows. Token provider rules and credential
// scopes on those rows name no single provider and drop with them.
package migrations

import (
	"context"
	"fmt"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// pooledNetworkPrefix starts the id of every network provider row.
const pooledNetworkPrefix = "network:"

// splitNetworkModel splits "<provider>/<model>", the part of a network
// model id after the network provider.
func splitNetworkModel(rest string) (string, string, bool) {
	providerID, modelName, ok := strings.Cut(rest, "/")
	if !ok || providerID == "" || modelName == "" {
		return "", "", false
	}
	return providerID, modelName, true
}

func upPooledNetwork(transaction *gorm.DB) error {
	ctx := context.Background()
	providers, err := query.Find[providerInstanceSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read providers: %w", err)
	}
	exists := map[string]bool{}
	networkRows := []providerInstanceSnapshot{}
	for _, row := range providers {
		exists[row.ID] = true
		if row.TypeKey == "network" && strings.HasPrefix(row.ID, pooledNetworkPrefix) {
			networkRows = append(networkRows, row)
		}
	}
	if len(networkRows) == 0 {
		return nil
	}
	ensure := func(providerID string, template providerInstanceSnapshot) error {
		if exists[providerID] {
			return nil
		}
		row := providerInstanceSnapshot{
			ID:           providerID,
			Name:         providerID,
			TypeKey:      "network",
			IsUIReadonly: true,
			Settings:     map[string]any{"models_auto_sync": false, "test_imported_models": false, "disable_failed_models": false},
			CreatedAt:    template.CreatedAt,
			UpdatedAt:    template.UpdatedAt,
		}
		if err := query.Create(ctx, transaction, &row); err != nil {
			return fmt.Errorf("create network-backed provider %q: %w", providerID, err)
		}
		exists[providerID] = true
		return nil
	}
	for _, network := range networkRows {
		prefix := network.ID + "/"
		if err := rewriteTokenModels(ctx, transaction, network, prefix, ensure); err != nil {
			return err
		}
		if err := rewriteVirtualMembers(ctx, transaction, network, ensure); err != nil {
			return err
		}
		if err := rewriteModelOverrides(ctx, transaction, network, ensure); err != nil {
			return err
		}
		if _, err := query.Delete[providerInstanceSnapshot](ctx, transaction, clause.Eq{Column: "id", Value: network.ID}); err != nil {
			return fmt.Errorf("delete provider %q: %w", network.ID, err)
		}
	}
	return nil
}

func rewriteTokenModels(ctx context.Context, transaction *gorm.DB, network providerInstanceSnapshot, prefix string, ensure func(string, providerInstanceSnapshot) error) error {
	rows, err := query.Find[tokenAllowedModelProviderSnapshot](ctx, transaction, clause.Eq{Column: "provider_id", Value: network.ID})
	if err != nil {
		return fmt.Errorf("read token models of %q: %w", network.ID, err)
	}
	for _, row := range rows {
		providerID, modelName, ok := splitNetworkModel(strings.TrimPrefix(row.ModelID, prefix))
		if ok {
			if err := ensure(providerID, network); err != nil {
				return err
			}
			rewritten := tokenAllowedModelProviderSnapshot{TokenID: row.TokenID, ModelID: providerID + "/" + modelName, ProviderID: providerID}
			if err := query.Create(ctx, transaction, &rewritten, clause.OnConflict{DoNothing: true}); err != nil {
				return fmt.Errorf("rewrite token model %q: %w", row.ModelID, err)
			}
		}
		if _, err := query.Delete[tokenAllowedModelProviderSnapshot](ctx, transaction, clause.Eq{Column: "token_id", Value: row.TokenID}, clause.Eq{Column: "model_id", Value: row.ModelID}); err != nil {
			return fmt.Errorf("delete token model %q: %w", row.ModelID, err)
		}
	}
	return nil
}

func rewriteVirtualMembers(ctx context.Context, transaction *gorm.DB, network providerInstanceSnapshot, ensure func(string, providerInstanceSnapshot) error) error {
	rows, err := query.Find[virtualModelMemberSnapshot](ctx, transaction, clause.Eq{Column: "provider_id", Value: network.ID})
	if err != nil {
		return fmt.Errorf("read virtual members of %q: %w", network.ID, err)
	}
	for _, row := range rows {
		key := []clause.Expression{clause.Eq{Column: "virtual_model_id", Value: row.VirtualModelID}, clause.Eq{Column: "position", Value: row.Position}}
		providerID, modelName, ok := splitNetworkModel(row.ModelName)
		if !ok {
			if _, err := query.Delete[virtualModelMemberSnapshot](ctx, transaction, key...); err != nil {
				return fmt.Errorf("delete virtual member %q: %w", row.ModelName, err)
			}
			continue
		}
		if err := ensure(providerID, network); err != nil {
			return err
		}
		if _, err := query.Update[virtualModelMemberSnapshot](ctx, transaction, "provider_id", providerID, key...); err != nil {
			return fmt.Errorf("rewrite virtual member provider: %w", err)
		}
		if _, err := query.Update[virtualModelMemberSnapshot](ctx, transaction, "model_name", modelName, key...); err != nil {
			return fmt.Errorf("rewrite virtual member model: %w", err)
		}
	}
	return nil
}

func rewriteModelOverrides(ctx context.Context, transaction *gorm.DB, network providerInstanceSnapshot, ensure func(string, providerInstanceSnapshot) error) error {
	rows, err := query.Find[modelOverrideSnapshot](ctx, transaction, clause.Eq{Column: "provider_id", Value: network.ID})
	if err != nil {
		return fmt.Errorf("read model overrides of %q: %w", network.ID, err)
	}
	for _, row := range rows {
		providerID, modelName, ok := splitNetworkModel(row.ModelName)
		if !ok {
			continue
		}
		if err := ensure(providerID, network); err != nil {
			return err
		}
		owner := []clause.Expression{clause.Eq{Column: "provider_id", Value: row.ProviderID}, clause.Eq{Column: "model_name", Value: row.ModelName}}
		capabilities, err := query.Find[modelOverrideCapabilitySnapshot](ctx, transaction, owner...)
		if err != nil {
			return fmt.Errorf("read override capabilities: %w", err)
		}
		modalities, err := query.Find[modelOverrideModalitySnapshot](ctx, transaction, owner...)
		if err != nil {
			return fmt.Errorf("read override modalities: %w", err)
		}
		if _, err := query.First[modelOverrideSnapshot](ctx, transaction, clause.Eq{Column: "provider_id", Value: providerID}, clause.Eq{Column: "model_name", Value: modelName}); err == nil {
			continue
		}
		rewritten := modelOverrideSnapshot{ProviderID: providerID, ModelName: modelName, Disabled: row.Disabled, Custom: row.Custom, DisplayName: row.DisplayName}
		if err := query.Create(ctx, transaction, &rewritten); err != nil {
			return fmt.Errorf("rewrite model override %q: %w", row.ModelName, err)
		}
		for _, capability := range capabilities {
			child := modelOverrideCapabilitySnapshot{ProviderID: providerID, ModelName: modelName, Capability: capability.Capability}
			if err := query.Create(ctx, transaction, &child); err != nil {
				return fmt.Errorf("rewrite override capability: %w", err)
			}
		}
		for _, modality := range modalities {
			child := modelOverrideModalitySnapshot{ProviderID: providerID, ModelName: modelName, Direction: modality.Direction, Modality: modality.Modality}
			if err := query.Create(ctx, transaction, &child); err != nil {
				return fmt.Errorf("rewrite override modality: %w", err)
			}
		}
	}
	return nil
}
