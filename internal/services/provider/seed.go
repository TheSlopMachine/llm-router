package provider

import (
	"context"
	stdErrors "errors"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// EnsureSeeded creates the virtual-models row and one provider row per
// enabled Lua plugin type key when none exists yet, keeping fresh installs
// routable without manual provider setup. Seeded rows carry no icon: the
// plugin type owns it (see Icon). Seeded rows are marked UI-readonly; the
// virtual-models row is additionally UI-hidden.
func (s *GormService) EnsureSeeded(ctx context.Context) error {
	ensure := func(identifier, name, typeKey string) error {
		if existing, err := s.Get(ctx, identifier); err == nil {
			if existing.TypeKey == TypeNetwork && typeKey != TypeNetwork {
				return s.adoptSeed(ctx, identifier, name, typeKey)
			}
			if s.logger != nil {
				s.logger.Debug("Provider seed skipped", "provider_id", identifier, "type", typeKey)
			}
			return nil
		}
		if s.logger != nil {
			s.logger.Debug("Provider seed creation started", "provider_id", identifier, "type", typeKey)
		}
		now := util.Now()
		candidate := &models.ProviderInstance{
			ID:           identifier,
			Name:         name,
			TypeKey:      typeKey,
			Config:       map[string]any{},
			IsUIReadonly: true,
			IsUIHidden:   typeKey == TypeVirtual,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := s.createSeedRow(ctx, candidate); err != nil {
			return err
		}
		if s.logger != nil {
			s.logger.Info("Provider seed created", "provider_id", identifier, "type", typeKey)
		}
		s.notifyChanged(Change{ProviderID: identifier})
		return nil
	}
	if err := ensure(TypeVirtual, "Virtual models", TypeVirtual); err != nil {
		return err
	}
	if s.luaService == nil {
		return nil
	}
	records, err := s.luaService.ListSQLite(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("Provider seed list fails", "error", err)
		}
		return err
	}
	seen := map[string]string{}
	for _, record := range records {
		for _, key := range record.TypeKeys() {
			if _, ok := seen[key]; !ok {
				seen[key] = record.DisplayName
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		existing, err := s.GetByType(ctx, key)
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			continue
		}
		name := seen[key]
		if strings.TrimSpace(name) == "" {
			name = key
		}
		if err := ensure(key, name, key); err != nil {
			return err
		}
	}
	return nil
}

// adoptSeed turns the network-backed row of a newly installed plugin type
// into its seeded local row.
func (s *GormService) adoptSeed(ctx context.Context, identifier, name, typeKey string) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		row, err := query.First[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "id", Value: identifier})
		if err != nil {
			return db.Translate(err)
		}
		if row.TypeKey != TypeNetwork {
			return nil
		}
		_, err = adoptInTransaction(ctx, transaction, row, &models.ProviderInstance{Name: name, TypeKey: typeKey, Config: map[string]any{}, IsUIReadonly: true})
		return err
	}); err != nil {
		return err
	}
	if s.logger != nil {
		s.logger.Info("Provider adopted", "provider_id", identifier, "type", typeKey)
	}
	s.notifyChanged(Change{ProviderID: identifier, DiscoveryChanged: true})
	return nil
}

// SyncDefaultProviders seeds the built-in provider rows. Runtime plugin
// changes call it so newly installed types gain their default rows.
func (s *GormService) SyncDefaultProviders(ctx context.Context) error {
	return s.EnsureSeeded(ctx)
}

// PinNetworkSettings stores the model automation of a network-backed
// provider off: it has no upstream of its own, and each probe would spend a
// peer's limits. Every write of a network-backed configuration passes
// through it.
func PinNetworkSettings(configuration map[string]any) map[string]any {
	configuration[ModelsAutoSyncKey] = false
	configuration["test_imported_models"] = false
	configuration["disable_failed_models"] = false
	return configuration
}

// SetNetworkOffers sets the check of whether a network peer offers a
// provider id (called once from server.New). Delete keeps the row of such
// a provider, so token rules and virtual members that reference it stay.
func (s *GormService) SetNetworkOffers(offered func(providerID string) bool) {
	s.networkOffers = offered
}

func (s *GormService) offeredByNetwork(providerID string) bool {
	return s.networkOffers != nil && s.networkOffers(providerID)
}

// EnsureNetworkBacked creates the network-backed row of a provider id a
// peer offers when no row has that id.
func (s *GormService) EnsureNetworkBacked(ctx context.Context, identifier, name string) error {
	if _, err := s.Get(ctx, identifier); err == nil {
		return nil
	} else if !stdErrors.Is(err, apierrors.ErrNotFound) {
		return err
	}
	if strings.TrimSpace(name) == "" {
		name = identifier
	}
	now := util.Now()
	candidate := &models.ProviderInstance{
		ID:           identifier,
		Name:         name,
		TypeKey:      TypeNetwork,
		Config:       PinNetworkSettings(map[string]any{}),
		IsUIReadonly: true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.createSeedRow(ctx, candidate); err != nil {
		if stdErrors.Is(err, apierrors.ErrAlreadyExists) {
			return nil
		}
		return err
	}
	if s.logger != nil {
		s.logger.Info("Provider created", "provider_id", identifier, "type", TypeNetwork)
	}
	s.notifyChanged(Change{ProviderID: identifier})
	return nil
}

// adoptInTransaction turns a network-backed row into a local row of
// another type in place. Token rules, model overrides and virtual members
// keep pointing at it.
func adoptInTransaction(ctx context.Context, transaction *gorm.DB, row record.ProviderInstance, instance *models.ProviderInstance) (*models.ProviderInstance, error) {
	adopted := *instance
	adopted.ID = row.ID
	adopted.Disabled = row.Disabled
	adopted.DisabledBy = row.DisabledBy
	adopted.DisabledReason = row.DisabledReason
	adopted.DisabledAt = row.DisabledAt
	adopted.CreatedAt = row.CreatedAt
	adopted.UpdatedAt = util.Now()
	replacement := providerRecordFromModel(&adopted)
	rows := []record.ProviderInstance{replacement}
	if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		return nil, db.Translate(err)
	}
	return providerModelFromRecord(replacement), nil
}

// releaseInTransaction turns a local row back into a network-backed row:
// its keys, configuration and network shares go, its id and the rules that
// reference it stay.
func releaseInTransaction(ctx context.Context, transaction *gorm.DB, row record.ProviderInstance) error {
	if _, err := query.Delete[record.NetworkShare](ctx, transaction, clause.Eq{Column: "provider_id", Value: row.ID}); err != nil {
		return db.Translate(err)
	}
	if _, err := query.Delete[record.Credential](ctx, transaction, clause.Eq{Column: "provider_id", Value: row.ID}); err != nil {
		return db.Translate(err)
	}
	released := &models.ProviderInstance{
		ID:             row.ID,
		Name:           row.Name,
		TypeKey:        TypeNetwork,
		Config:         PinNetworkSettings(map[string]any{}),
		Disabled:       row.Disabled,
		DisabledBy:     row.DisabledBy,
		DisabledReason: row.DisabledReason,
		DisabledAt:     row.DisabledAt,
		IsUIReadonly:   true,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      util.Now(),
	}
	rows := []record.ProviderInstance{providerRecordFromModel(released)}
	if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		return db.Translate(err)
	}
	return nil
}

// createSeedRow inserts a seed row with its UI flags verbatim. The public
// Create path cannot serve seeds: it never stamps the core-managed flags.
func (s *GormService) createSeedRow(ctx context.Context, instance *models.ProviderInstance) error {
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	row := providerRecordFromModel(instance)
	if err := query.Create(ctx, s.database.Handle, &row); err != nil {
		if s.logger != nil {
			s.logger.Error("Provider seed create fails", "provider_id", instance.ID, "type", instance.TypeKey, "error", err)
		}
		return db.Translate(err)
	}
	return nil
}
