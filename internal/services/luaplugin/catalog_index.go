package luaplugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
)

// providerCatalog is what the last catalog fetch of a provider said beyond
// the model cards.
type providerCatalog struct {
	// credentials lists the ids of the credentials that list each model. It
	// is nil when the provider lists models once for all credentials.
	credentials map[string][]string
	// groups is the meter group of each model that has one.
	groups map[string]string
}

// catalogIndex holds the catalog of every provider. Each fetch stores it, so
// it survives a restart.
type catalogIndex struct {
	mutex     sync.RWMutex
	providers map[string]providerCatalog
}

func newCatalogIndex() *catalogIndex {
	return &catalogIndex{providers: map[string]providerCatalog{}}
}

func (index *catalogIndex) get(providerID string) providerCatalog {
	index.mutex.RLock()
	defer index.mutex.RUnlock()
	return index.providers[providerID]
}

func (index *catalogIndex) set(providerID string, catalog providerCatalog) {
	index.mutex.Lock()
	defer index.mutex.Unlock()
	index.providers[providerID] = catalog
}

// ModelGroup returns the meter group of a model, or "".
func (s *Service) ModelGroup(providerID, model string) string {
	return s.catalogs.get(providerID).groups[model]
}

// ModelCredentials returns a copy of the model-to-credential-IDs index for a
// provider, or nil when the provider shares one catalog across credentials.
func (s *Service) ModelCredentials(providerID string) map[string][]string {
	credentials := s.catalogs.get(providerID).credentials
	if credentials == nil {
		return nil
	}
	copied := make(map[string][]string, len(credentials))
	for model, ids := range credentials {
		copied[model] = slices.Clone(ids)
	}
	return copied
}

// ModelsPerCredential reports whether a provider type fetches a separate model
// catalog per credential.
func (s *Service) ModelsPerCredential(typeKey string) bool {
	_, provider, err := s.ProviderDescriptor(typeKey)
	return err == nil && provider.ModelsPerCredential
}

// credentialListsModel reports whether a credential listed a model. Before
// the first catalog fetch of a provider every credential qualifies, and the
// request decides.
func (s *Service) credentialListsModel(providerID, credentialID, model string) bool {
	credentials := s.catalogs.get(providerID).credentials
	return credentials == nil || slices.Contains(credentials[model], credentialID)
}

// loadCatalogs reads the stored catalogs.
func (s *Service) loadCatalogs(ctx context.Context) error {
	rows, err := query.Find[record.PluginCatalog](ctx, s.cache)
	if err != nil {
		return fmt.Errorf("load plugin catalogs: %w", err)
	}
	for _, row := range rows {
		var catalog providerCatalog
		if err := json.Unmarshal(row.Credentials, &catalog.credentials); err != nil {
			return fmt.Errorf("decode the catalog of provider %q: %w", row.ProviderID, err)
		}
		if err := json.Unmarshal(row.Groups, &catalog.groups); err != nil {
			return fmt.Errorf("decode the meter groups of provider %q: %w", row.ProviderID, err)
		}
		s.catalogs.set(row.ProviderID, catalog)
	}
	return nil
}

// storeCatalog replaces the catalog of a provider.
func (s *Service) storeCatalog(ctx context.Context, providerID string, catalog providerCatalog) error {
	s.catalogs.set(providerID, catalog)
	if s.cache == nil {
		return nil
	}
	credentials, err := json.Marshal(catalog.credentials)
	if err != nil {
		return fmt.Errorf("encode the catalog of provider %q: %w", providerID, err)
	}
	groups, err := json.Marshal(catalog.groups)
	if err != nil {
		return fmt.Errorf("encode the meter groups of provider %q: %w", providerID, err)
	}
	row := record.PluginCatalog{ProviderID: providerID, Credentials: credentials, Groups: groups}
	if err := query.Create(ctx, s.cache, &row, clause.OnConflict{UpdateAll: true}); err != nil {
		return fmt.Errorf("store the catalog of provider %q: %w", providerID, err)
	}
	return nil
}

// ForgetCredentials removes deleted credential IDs from every stored
// per-credential catalog index.
func (s *Service) ForgetCredentials(ctx context.Context, credentialIDs []string) error {
	if len(credentialIDs) == 0 {
		return nil
	}
	removed := make(map[string]bool, len(credentialIDs))
	for _, id := range credentialIDs {
		removed[id] = true
	}
	s.catalogs.mutex.Lock()
	var changed []struct {
		providerID string
		catalog    providerCatalog
	}
	for providerID, catalog := range s.catalogs.providers {
		if catalog.credentials == nil {
			continue
		}
		dirty := false
		updated := make(map[string][]string, len(catalog.credentials))
		for model, ids := range catalog.credentials {
			kept := make([]string, 0, len(ids))
			for _, id := range ids {
				if removed[id] {
					dirty = true
					continue
				}
				kept = append(kept, id)
			}
			if len(kept) > 0 {
				updated[model] = kept
			}
		}
		if dirty {
			next := providerCatalog{credentials: updated, groups: catalog.groups}
			s.catalogs.providers[providerID] = next
			changed = append(changed, struct {
				providerID string
				catalog    providerCatalog
			}{providerID: providerID, catalog: next})
		}
	}
	s.catalogs.mutex.Unlock()
	if s.cache == nil {
		return nil
	}
	for _, entry := range changed {
		credentials, err := json.Marshal(entry.catalog.credentials)
		if err != nil {
			return fmt.Errorf("encode the catalog of provider %q: %w", entry.providerID, err)
		}
		groups, err := json.Marshal(entry.catalog.groups)
		if err != nil {
			return fmt.Errorf("encode the meter groups of provider %q: %w", entry.providerID, err)
		}
		row := record.PluginCatalog{ProviderID: entry.providerID, Credentials: credentials, Groups: groups}
		if err := query.Create(ctx, s.cache, &row, clause.OnConflict{UpdateAll: true}); err != nil {
			return fmt.Errorf("store the catalog of provider %q: %w", entry.providerID, err)
		}
	}
	return nil
}

// ForgetProvider drops the catalog of a deleted provider.
func (s *Service) ForgetProvider(ctx context.Context, providerID string) error {
	s.catalogs.mutex.Lock()
	delete(s.catalogs.providers, providerID)
	s.catalogs.mutex.Unlock()
	if s.cache == nil {
		return nil
	}
	if _, err := query.Delete[record.PluginCatalog](ctx, s.cache, clause.Eq{Column: "provider_id", Value: providerID}); err != nil {
		return fmt.Errorf("delete the catalog of provider %q: %w", providerID, err)
	}
	return nil
}
