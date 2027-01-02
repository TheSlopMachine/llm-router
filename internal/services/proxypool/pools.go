package proxypool

import (
	"context"
	"fmt"
	"strings"

	stdErrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// orderProxyPoolsByName sorts custom pool rows by name.
func orderProxyPoolsByName() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "name"}}}}
}

// BuiltinFreePoolID is the seeded free-pool row: the provider
// proxy_pool_id foreign key references it when operators select the "auto"
// pool. It carries no entries; the library free pool serves them live.
const BuiltinFreePoolID = "auto"

// EnsureBuiltinFreePool inserts the built-in free-pool row when missing.
// Existing rows stay untouched: reruns never rewrite timestamps. Call it
// wherever provider rows with proxy references write without the proxypool
// service in the stack; server wiring seeds it through New.
func EnsureBuiltinFreePool(ctx context.Context, database *db.Database) error {
	if _, err := query.First[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: BuiltinFreePoolID}); err == nil {
		return nil
	} else if !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
		return db.Translate(err)
	}
	now := util.Now().UTC()
	row := record.ProxyPool{
		ID: BuiltinFreePoolID, Name: BuiltinFreePoolID, Builtin: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := query.Create(ctx, database.Handle, &row); err != nil {
		return db.Translate(err)
	}
	return nil
}

// ListCustomPools returns every manually managed proxy pool by name order.
// Built-in rows (the free pool) stay out: they are not custom pools.
func (s *Service) ListCustomPools(ctx context.Context) ([]*models.CustomProxyPool, error) {
	database, err := s.requireHandle()
	if err != nil {
		s.currentLogger().Debug("Custom proxy pool listing fails", "error", err)
		return nil, err
	}
	rows, err := query.Find[record.ProxyPool](ctx, database.Handle,
		clause.Eq{Column: "builtin", Value: false},
		orderProxyPoolsByName())
	if err != nil {
		translated := db.Translate(err)
		s.currentLogger().Debug("Custom proxy pool listing fails", "error", translated)
		return nil, translated
	}
	result := make([]*models.CustomProxyPool, 0, len(rows))
	for _, row := range rows {
		entries, err := query.Find[record.ProxyPoolEntry](ctx, database.Handle,
			clause.Eq{Column: "pool_id", Value: row.ID},
			clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "position"}}}})
		if err != nil {
			translated := db.Translate(err)
			s.currentLogger().Debug("Custom proxy pool listing fails", "error", translated)
			return nil, translated
		}
		restored := recordsToCustomPool(row, entries)
		result = append(result, &restored)
	}
	s.currentLogger().Debug("Listing custom proxy pools", "count", len(result))
	return result, nil
}

// SaveCustomPool creates or replaces a custom pool. IDs are slugified from
// the name when empty; entries with empty URLs are dropped. One transaction
// holds the pool upsert, the entry wipe, and the entry inserts on the
// transaction handle only.
func (s *Service) SaveCustomPool(ctx context.Context, pool *models.CustomProxyPool) (*models.CustomProxyPool, error) {
	if pool == nil {
		err := fmt.Errorf("custom proxy pool is required")
		s.currentLogger().Debug("Custom proxy pool save fails", "error", err)
		return nil, err
	}
	name := strings.TrimSpace(pool.Name)
	if name == "" {
		err := fmt.Errorf("custom proxy pool name is required")
		s.currentLogger().Debug("Custom proxy pool save fails", "error", err)
		return nil, err
	}
	identifier := strings.TrimSpace(pool.ID)
	if identifier == "" {
		identifier = slugify(name)
	}
	entries := make([]models.ProxyEntry, 0, len(pool.Entries))
	for _, entry := range pool.Entries {
		entryURL := strings.TrimSpace(entry.URL)
		if entryURL == "" {
			continue
		}
		entries = append(entries, models.ProxyEntry{URL: entryURL, Country: strings.ToUpper(strings.TrimSpace(entry.Country))})
	}
	database, err := s.requireHandle()
	if err != nil {
		s.currentLogger().Debug("Custom proxy pool save fails", "pool", identifier, "error", err)
		return nil, err
	}
	now := util.Now().UTC()
	saved := &models.CustomProxyPool{ID: identifier, Name: name, Entries: entries, CreatedAt: pool.CreatedAt, UpdatedAt: now}
	if saved.CreatedAt.IsZero() {
		if previous, err := query.First[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: identifier}); err == nil {
			saved.CreatedAt = previous.CreatedAt
		} else if !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
			translated := db.Translate(err)
			s.currentLogger().Debug("Custom proxy pool save fails", "pool", identifier, "error", translated)
			return nil, translated
		} else {
			saved.CreatedAt = now
		}
	}
	stored, persistedEntries := customPoolToRecords(*saved)
	if previous, err := query.First[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: identifier}); err == nil {
		// Built-in rows stay built-in: a save over the free-pool ID
		// replaces entries, never the managed flag.
		stored.Builtin = previous.Builtin
		stored.CreatedAt = previous.CreatedAt
	} else if !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
		translated := db.Translate(err)
		s.currentLogger().Debug("Custom proxy pool save fails", "pool", identifier, "error", translated)
		return nil, translated
	}
	if err := database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows := []record.ProxyPool{stored}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		if _, err := query.Delete[record.ProxyPoolEntry](ctx, transaction, clause.Eq{Column: "pool_id", Value: identifier}); err != nil {
			return db.Translate(err)
		}
		if len(persistedEntries) > 0 {
			entriesCopy := append([]record.ProxyPoolEntry(nil), persistedEntries...)
			if err := query.CreateInBatches(ctx, transaction, &entriesCopy, 500); err != nil {
				return db.Translate(err)
			}
		}
		return nil
	}); err != nil {
		s.currentLogger().Debug("Custom proxy pool save fails", "pool", identifier, "error", err)
		return nil, err
	}
	s.invalidateCustomPools()
	s.currentLogger().Info("Saving custom proxy pool", "pool", identifier, "count", len(entries))
	return saved, nil
}

// DeleteCustomPool removes a custom pool by ID. Any provider using the pool
// has its proxy settings cleared in the same transaction so the pool foreign
// key allows the delete and traffic moves to direct routing. Entries cascade
// from the pool foreign key. Built-in rows refuse: the free pool is not
// custom. A zero-row delete reports the not-found sentinel.
func (s *Service) DeleteCustomPool(ctx context.Context, identifier string) error {
	if strings.TrimSpace(identifier) == "" {
		err := fmt.Errorf("custom proxy pool id is required")
		s.currentLogger().Debug("Custom proxy pool deletion fails", "error", err)
		return err
	}
	database, err := s.requireHandle()
	if err != nil {
		s.currentLogger().Debug("Custom proxy pool deletion fails", "pool", strings.TrimSpace(identifier), "error", err)
		return err
	}
	trimmed := strings.TrimSpace(identifier)
	var detachedProviderIDs []string
	err = database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		existing, err := query.First[record.ProxyPool](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			translated := db.Translate(err)
			if stdErrors.Is(translated, apierrors.ErrNotFound) {
				return fmt.Errorf("proxy pool %q: %w", trimmed, apierrors.ErrNotFound)
			}
			return translated
		}
		if existing.Builtin {
			return fmt.Errorf("proxy pool %q is built-in: %w", trimmed, apierrors.ErrInvalidInput)
		}
		referencing, err := query.Find[record.ProviderInstance](ctx, transaction, clause.Eq{Column: "proxy_pool_id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		if len(referencing) > 0 {
			updatedAt := util.Now().UTC()
			detachedProviderIDs = make([]string, 0, len(referencing))
			for i := range referencing {
				// Clear every proxy column so detached providers match a disabled
				// proxy switch instead of keeping stale countries, fallback, or TTL.
				referencing[i].ProxyPoolID = nil
				referencing[i].ProxyCountries = nil
				referencing[i].ProxyFallback = ""
				referencing[i].ProxyStickyTTLSeconds = 0
				referencing[i].UpdatedAt = updatedAt
				detachedProviderIDs = append(detachedProviderIDs, referencing[i].ID)
			}
			if err := query.CreateInBatches(ctx, transaction, &referencing, 500, clause.OnConflict{
				Columns:   []clause.Column{{Name: "id"}},
				UpdateAll: true,
			}); err != nil {
				return db.Translate(err)
			}
		}
		affected, err := query.Delete[record.ProxyPool](ctx, transaction, clause.Eq{Column: "id", Value: trimmed})
		if err != nil {
			return db.Translate(err)
		}
		if affected == 0 {
			return fmt.Errorf("proxy pool %q: %w", trimmed, apierrors.ErrNotFound)
		}
		return nil
	})
	if err != nil {
		s.currentLogger().Debug("Custom proxy pool deletion fails", "pool", trimmed, "error", err)
		return err
	}
	s.invalidateCustomPools()
	for _, providerID := range detachedProviderIDs {
		s.InvalidateProviderPolicy(providerID)
	}
	if len(detachedProviderIDs) > 0 {
		s.notifyPolicyChanged()
	}
	s.currentLogger().Info("Deleting custom proxy pool", "pool", trimmed, "detached_providers", detachedProviderIDs)
	return nil
}

func (s *Service) findCustomPool(ctx context.Context, poolReference string) (*models.CustomProxyPool, error) {
	database, err := s.requireHandle()
	if err != nil {
		return nil, err
	}
	if row, err := query.First[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: poolReference}); err == nil {
		entries, err := query.Find[record.ProxyPoolEntry](ctx, database.Handle,
			clause.Eq{Column: "pool_id", Value: row.ID},
			clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "position"}}}})
		if err != nil {
			return nil, db.Translate(err)
		}
		restored := recordsToCustomPool(row, entries)
		return &restored, nil
	} else if !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
		return nil, db.Translate(err)
	}
	all, err := s.ListCustomPools(ctx)
	if err != nil {
		return nil, err
	}
	for _, customPool := range all {
		if customPool != nil && strings.EqualFold(customPool.Name, poolReference) {
			return customPool, nil
		}
	}
	return nil, fmt.Errorf("proxy pool %q not found", poolReference)
}

func slugify(name string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			builder.WriteRune('-')
		}
	}
	slug := strings.Trim(builder.String(), "-")
	if slug == "" {
		slug = "pool"
	}
	return slug
}

// requireHandle fails closed when either SQLite handle is missing.
func (s *Service) requireHandle() (*db.Database, error) {
	if s == nil || s.database == nil || s.database.Handle == nil || s.database.Cache == nil {
		return nil, fmt.Errorf("proxypool sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.database, nil
}
