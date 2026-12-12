package provider

import (
	"context"
	stdErrors "errors"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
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
		if _, err := s.Get(ctx, identifier); err == nil {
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
		for _, key := range record.TypeKeys {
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

// SyncDefaultProviders seeds the built-in provider rows. Runtime plugin
// changes call it so newly installed types gain their default rows.
func (s *GormService) SyncDefaultProviders(ctx context.Context) error {
	return s.EnsureSeeded(ctx)
}

// NetworkIDSettingKey is the setting of a network provider that names its
// network, so the backend can find the network from the provider config.
const NetworkIDSettingKey = "network_id"

// PinNetworkSettings stores the model import probes of a network provider
// off: each probe would spend a peer's limits. Every write of a network
// provider configuration passes through it.
func PinNetworkSettings(configuration map[string]any) map[string]any {
	configuration["test_imported_models"] = false
	configuration["disable_failed_models"] = false
	return configuration
}

// NetworkProviderID returns the provider id that serves a network slug.
func NetworkProviderID(slug string) string {
	return TypeNetwork + ":" + slug
}

// EnsureNetworkProvider creates the read-only provider row of a network
// when it is missing.
func (s *GormService) EnsureNetworkProvider(ctx context.Context, slug, name, networkID string) (string, error) {
	identifier := NetworkProviderID(slug)
	if _, err := s.Get(ctx, identifier); err == nil {
		return identifier, nil
	} else if !stdErrors.Is(err, apierrors.ErrNotFound) {
		return "", err
	}
	now := util.Now()
	candidate := &models.ProviderInstance{
		ID:           identifier,
		Name:         name,
		TypeKey:      TypeNetwork,
		Config:       PinNetworkSettings(map[string]any{NetworkIDSettingKey: networkID}),
		IsUIReadonly: true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.createSeedRow(ctx, candidate); err != nil {
		return "", err
	}
	if s.logger != nil {
		s.logger.Info("Provider created", "provider_id", identifier, "type", TypeNetwork)
	}
	s.notifyChanged(Change{ProviderID: identifier})
	return identifier, nil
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
