// Provider virtual default off owns migration version 15 of the durable database.
//
// Managed virtual models were on for every provider unless switched off, and
// each new one started disabled. Now they are off unless switched on, and each
// new one starts enabled. Version 15 rebuilds provider_virtual_settings with
// the switched-on rows: a provider stays on when one of its managed virtual
// models is enabled. Its other managed models keep their switches. A provider
// whose managed models are all disabled goes off and loses them, as a switch
// off does. A provider switched off stays off.
package migrations

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type providerVirtualSwitchSnapshot struct {
	ProviderID        string                   `gorm:"primaryKey"`
	Provider          providerInstanceSnapshot `gorm:"foreignKey:ProviderID;references:ID;belongsTo;constraint:OnDelete:CASCADE"`
	Enabled           bool                     `gorm:"not null"`
	DisabledEndpoints []string                 `gorm:"serializer:json;not null"`
	UpdatedAt         time.Time                `gorm:"not null"`
}

// TableName pins the provider virtual settings table name.
func (providerVirtualSwitchSnapshot) TableName() string {
	return "provider_virtual_settings"
}

func upProviderVirtualDefaultOff(transaction *gorm.DB) error {
	ctx := context.Background()
	previous, err := query.Find[providerVirtualSettingSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read provider virtual settings: %w", err)
	}
	switchedOff := map[string]bool{}
	for _, row := range previous {
		if row.Disabled {
			switchedOff[row.ProviderID] = true
		}
	}
	virtualModels, err := query.Find[virtualModelSnapshot](ctx, transaction)
	if err != nil {
		return fmt.Errorf("read virtual models: %w", err)
	}
	managedIDs := map[string][]any{}
	anyEnabled := map[string]bool{}
	for _, row := range virtualModels {
		if row.ManagedProviderID == nil {
			continue
		}
		providerID := *row.ManagedProviderID
		managedIDs[providerID] = append(managedIDs[providerID], row.ID)
		if !row.Disabled {
			anyEnabled[providerID] = true
		}
	}
	now := time.Now().UTC()
	switchedOn := []providerVirtualSwitchSnapshot{}
	for providerID, ids := range managedIDs {
		if switchedOff[providerID] {
			continue
		}
		if anyEnabled[providerID] {
			switchedOn = append(switchedOn, providerVirtualSwitchSnapshot{ProviderID: providerID, Enabled: true, DisabledEndpoints: []string{}, UpdatedAt: now})
			continue
		}
		if _, err := query.Delete[virtualModelSnapshot](ctx, transaction, clause.IN{Column: "id", Values: ids}); err != nil {
			return fmt.Errorf("delete disabled managed virtual models of provider %q: %w", providerID, err)
		}
	}
	migrator := transaction.Migrator()
	if err := migrator.DropTable(&providerVirtualSettingSnapshot{}); err != nil {
		return fmt.Errorf("drop provider_virtual_settings: %w", err)
	}
	if err := migrator.CreateTable(&providerVirtualSwitchSnapshot{}); err != nil {
		return fmt.Errorf("create provider_virtual_settings: %w", err)
	}
	if len(switchedOn) == 0 {
		return nil
	}
	if err := query.CreateInBatches(ctx, transaction, &switchedOn, len(switchedOn)); err != nil {
		return fmt.Errorf("write provider virtual settings: %w", err)
	}
	return nil
}
