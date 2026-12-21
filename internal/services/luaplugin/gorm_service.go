package luaplugin

import (
	"context"
	"errors"
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Service) requireHandle() error {
	if s == nil || s.database == nil || s.cache == nil {
		return fmt.Errorf("luaplugin sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return nil
}

func orderByID() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "id"}}}}
}

func orderByHost() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "host"}}}}
}

// writeRecord upserts the plugin row and replaces its allow host rows in
// one transaction.
func (s *Service) writeRecord(ctx context.Context, pluginRecord *PluginRecord) error {
	if err := s.requireHandle(); err != nil {
		return err
	}
	row, err := pluginRowFromRecord(pluginRecord)
	if err != nil {
		return err
	}
	return s.database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows := []record.Plugin{row}
		if err := query.CreateInBatches(ctx, transaction, &rows, 1, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		if _, err := query.Delete[record.PluginAllowHost](ctx, transaction, clause.Eq{Column: "plugin_id", Value: pluginRecord.ID}); err != nil {
			return db.Translate(err)
		}
		hosts := allowHostRowsFromRecord(pluginRecord)
		if len(hosts) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &hosts, 500); err != nil {
				return db.Translate(err)
			}
		}
		return nil
	})
}

// GetSQLite returns one plugin record.
func (s *Service) GetSQLite(ctx context.Context, pluginID string) (*PluginRecord, error) {
	if err := s.requireHandle(); err != nil {
		return nil, err
	}
	row, err := query.First[record.Plugin](ctx, s.database, clause.Eq{Column: "id", Value: pluginID})
	if err != nil {
		translated := db.Translate(err)
		if errors.Is(translated, apierrors.ErrNotFound) {
			return nil, fmt.Errorf("plugin %q: %w", pluginID, apierrors.ErrNotFound)
		}
		return nil, translated
	}
	hosts, err := query.Find[record.PluginAllowHost](ctx, s.database, clause.Eq{Column: "plugin_id", Value: pluginID}, orderByHost())
	if err != nil {
		return nil, db.Translate(err)
	}
	return pluginRecordFromRows(row, hosts)
}

// ListSQLite returns every plugin record, ordered by id.
func (s *Service) ListSQLite(ctx context.Context) ([]*PluginRecord, error) {
	if err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.Plugin](ctx, s.database, orderByID())
	if err != nil {
		return nil, db.Translate(err)
	}
	hostRows, err := query.Find[record.PluginAllowHost](ctx, s.database, orderByHost())
	if err != nil {
		return nil, db.Translate(err)
	}
	hostsByPlugin := map[string][]record.PluginAllowHost{}
	for _, host := range hostRows {
		hostsByPlugin[host.PluginID] = append(hostsByPlugin[host.PluginID], host)
	}
	records := make([]*PluginRecord, 0, len(rows))
	for _, row := range rows {
		pluginRecord, err := pluginRecordFromRows(row, hostsByPlugin[row.ID])
		if err != nil {
			return nil, err
		}
		records = append(records, pluginRecord)
	}
	return records, nil
}

// PluginNames maps every installed plugin id to its display name.
func (s *Service) PluginNames(ctx context.Context) (map[string]string, error) {
	if err := s.requireHandle(); err != nil {
		return nil, err
	}
	rows, err := query.Find[record.Plugin](ctx, s.database, clause.Select{Columns: []clause.Column{{Name: "id"}, {Name: "display_name"}}})
	if err != nil {
		return nil, db.Translate(err)
	}
	names := make(map[string]string, len(rows))
	for _, row := range rows {
		names[row.ID] = row.DisplayName
	}
	return names, nil
}
