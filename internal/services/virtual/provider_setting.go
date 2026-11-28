package virtual

import (
	"context"
	"fmt"
	"strings"

	stdErrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// ProviderVirtualSettings is the switch for a provider's managed virtual models.
type ProviderVirtualSettings struct {
	Enabled bool `json:"enabled"`
}

// providerSetting reads the switch row of a provider; nil means switched off.
func providerSetting(ctx context.Context, handle *gorm.DB, providerID string) (*record.ProviderVirtualSetting, error) {
	row, err := gorm.G[record.ProviderVirtualSetting](handle, clause.Eq{Column: "provider_id", Value: providerID}).First(ctx)
	if err != nil {
		translated := db.Translate(err)
		if stdErrors.Is(translated, apierrors.ErrNotFound) {
			return nil, nil
		}
		return nil, translated
	}
	return &row, nil
}

// ProviderSettings reports whether the provider's managed virtual models are on.
func (s *GormService) ProviderSettings(ctx context.Context, providerID string) (ProviderVirtualSettings, error) {
	if _, err := s.requireHandle(); err != nil {
		return ProviderVirtualSettings{}, err
	}
	trimmed := strings.TrimSpace(providerID)
	if _, err := s.providerService.Get(ctx, trimmed); err != nil {
		return ProviderVirtualSettings{}, err
	}
	setting, err := providerSetting(ctx, s.database.Handle.WithContext(ctx), trimmed)
	if err != nil {
		s.log().Error("Provider virtual settings lookup fails", "provider_id", trimmed, "error", err)
		return ProviderVirtualSettings{}, err
	}
	return ProviderVirtualSettings{Enabled: switchedOn(setting)}, nil
}

// switchedOn reports whether a switch row turns the managed virtual models on.
func switchedOn(setting *record.ProviderVirtualSetting) bool {
	return setting != nil && setting.Enabled
}

// SetProviderVirtualModelsEnabled switches a provider's managed virtual
// models. Off records which endpoints had their model switched off and
// deletes the managed models, so they are neither listed nor routable and
// sync creates none. On rebuilds them from the cache: every endpoint enabled
// except those recorded. Returns the provider's endpoint groups after the
// switch.
func (s *GormService) SetProviderVirtualModelsEnabled(ctx context.Context, providerID string, enabled bool) ([]ProviderVMGroup, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(providerID)
	if _, err := s.providerService.Get(ctx, trimmed); err != nil {
		return nil, err
	}
	if enabled {
		if err := s.switchProviderOn(ctx, trimmed); err != nil {
			return nil, err
		}
	} else if err := s.switchProviderOff(ctx, trimmed); err != nil {
		return nil, err
	}
	s.log().Info("Provider virtual models switched", "provider_id", trimmed, "enabled", enabled)
	return s.GroupsForProvider(ctx, trimmed)
}

// saveSetting writes the switch row of a provider.
func saveSetting(ctx context.Context, handle *gorm.DB, providerID string, enabled bool, disabledEndpoints []string) error {
	setting := record.ProviderVirtualSetting{ProviderID: providerID, Enabled: enabled, DisabledEndpoints: disabledEndpoints, UpdatedAt: util.Now()}
	if err := gorm.G[record.ProviderVirtualSetting](handle, clause.OnConflict{Columns: []clause.Column{{Name: "provider_id"}}, UpdateAll: true}).Create(ctx, &setting); err != nil {
		return db.Translate(err)
	}
	return nil
}

// switchProviderOff stores the switched-off endpoints and deletes the managed
// models in one transaction. A provider already off keeps its stored state.
func (s *GormService) switchProviderOff(ctx context.Context, providerID string) error {
	err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		existing, err := providerSetting(ctx, transaction, providerID)
		if err != nil {
			return err
		}
		if !switchedOn(existing) {
			return nil
		}
		managed, err := gorm.G[record.VirtualModel](transaction, clause.Eq{Column: "managed_provider_id", Value: providerID}).Find(ctx)
		if err != nil {
			return db.Translate(err)
		}
		disabledEndpoints := []string{}
		for _, row := range managed {
			if row.Disabled && row.ManagedEndpointSlug != nil {
				disabledEndpoints = append(disabledEndpoints, *row.ManagedEndpointSlug)
			}
		}
		if err := saveSetting(ctx, transaction, providerID, false, disabledEndpoints); err != nil {
			return err
		}
		if _, err := gorm.G[record.VirtualModel](transaction, clause.Eq{Column: "managed_provider_id", Value: providerID}).Delete(ctx); err != nil {
			return db.Translate(err)
		}
		return nil
	})
	if err != nil {
		s.log().Error("Provider virtual models switch fails", "provider_id", providerID, "operation", "switch_off", "error", err)
		return fmt.Errorf("switch off virtual models of provider %q: %w", providerID, err)
	}
	return nil
}

// switchProviderOn sets the on flag, rebuilds the managed models with the
// stored endpoints switched off, then drops the stored endpoints. A failed
// rebuild keeps them, so the next sync still leaves them off.
func (s *GormService) switchProviderOn(ctx context.Context, providerID string) error {
	handle := s.database.Handle.WithContext(ctx)
	existing, err := providerSetting(ctx, handle, providerID)
	if err != nil {
		s.log().Error("Provider virtual models switch fails", "provider_id", providerID, "operation", "read_setting", "error", err)
		return err
	}
	if switchedOn(existing) {
		return nil
	}
	disabledEndpoints := []string{}
	if existing != nil {
		disabledEndpoints = existing.DisabledEndpoints
	}
	if err := saveSetting(ctx, handle, providerID, true, disabledEndpoints); err != nil {
		s.log().Error("Provider virtual models switch fails", "provider_id", providerID, "operation", "set_flag", "error", err)
		return err
	}
	if _, err := s.SyncProviderModels(ctx, providerID); err != nil {
		return fmt.Errorf("switch on virtual models of provider %q: %w", providerID, err)
	}
	if err := saveSetting(ctx, handle, providerID, true, []string{}); err != nil {
		s.log().Error("Provider virtual models switch fails", "provider_id", providerID, "operation", "clear_endpoints", "error", err)
		return err
	}
	return nil
}
