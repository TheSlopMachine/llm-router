// Package config manages RouterConfiguration persisted in the
// instance_settings row.
package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	appconfig "github.com/TheSlopMachine/llm-router/internal/config"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/repository"
)

// instanceRowID pins the single instance_settings row. The table CHECK
// enforces id = 1; the service never reads or writes another identifier.
const instanceRowID int64 = 1

// Service manages RouterConfiguration.
type Service struct {
	sqlite     *db.Database
	settings   *repository.GormRepository[record.InstanceSetting]
	logger     *slog.Logger
	callbackMu sync.RWMutex
	onLogLevel func(string)
}

// New constructs a config Service on the SQLite handle.
func New(sqlite *db.Database) *Service {
	service := &Service{sqlite: sqlite}
	if sqlite != nil && sqlite.Handle != nil {
		service.settings = repository.NewGormRepository[record.InstanceSetting](sqlite.Handle, "id")
	}
	return service
}

// SetLogger wires structured logging.
func (s *Service) SetLogger(l *slog.Logger) { s.logger = l }

// SetOnLogLevel registers a callback invoked after PutSettings commits a
// log_level change. The argument is the normalized stored value ("" when unset).
func (s *Service) SetOnLogLevel(callback func(string)) {
	s.callbackMu.Lock()
	s.onLogLevel = callback
	s.callbackMu.Unlock()
}

// GetSettings returns the stored RouterConfiguration from instance_settings.
// A missing row returns the zero configuration, matching the previous behavior.
func (s *Service) GetSettings(ctx context.Context) (models.RouterConfiguration, error) {
	settings, err := s.requireSettings()
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("Get settings fails", "error", err)
		}
		return models.RouterConfiguration{}, err
	}
	row, err := settings.Get(ctx, clause.Eq{Column: "id", Value: instanceRowID})
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			if s.logger != nil {
				s.logger.Debug("Settings not found, using defaults")
			}
			return models.RouterConfiguration{}, nil
		}
		if s.logger != nil {
			s.logger.Debug("Get settings fails", "error", err)
		}
		return models.RouterConfiguration{}, fmt.Errorf("get instance settings: %w", err)
	}
	configuration := toRouterConfiguration(row)
	if s.logger != nil {
		s.logger.Debug("Settings retrieved", "models_filter", configuration.ModelsFilter, "disable_telemetry", configuration.DisableTelemetry)
	}
	return configuration, nil
}

// Calendar returns the calendar of the stored time zone and week start.
func (s *Service) Calendar(ctx context.Context) (calendar.Calendar, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return calendar.Calendar{}, err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return calendar.Calendar{}, err
	}
	location, err := calendar.LoadLocation(row.TimeZone)
	if err != nil {
		return calendar.Calendar{}, fmt.Errorf("stored time zone: %w", err)
	}
	return calendar.Calendar{Location: location, WeekStart: time.Weekday(row.WeekStart)}, nil
}

// DirectIPv6 reports whether connections without a proxy may use IPv6.
func (s *Service) DirectIPv6(ctx context.Context) (bool, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return false, err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return false, err
	}
	return row.DirectIPv6, nil
}

// MaxUploadBytes returns the configured per-upload size limit in bytes.
func (s *Service) MaxUploadBytes(ctx context.Context) (int64, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return models.DefaultMaxUploadBytes, err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return models.DefaultMaxUploadBytes, err
	}
	if row.MaxUploadBytes <= 0 {
		return models.DefaultMaxUploadBytes, nil
	}
	return row.MaxUploadBytes, nil
}

// FetchRemoteURLs reports whether plugins may download public http(s) URLs.
func (s *Service) FetchRemoteURLs(ctx context.Context) (bool, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return false, err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return false, err
	}
	return row.FetchRemoteURLs, nil
}

// PluginsAutoUpdate reports whether compatible repository updates install automatically.
func (s *Service) PluginsAutoUpdate(ctx context.Context) (bool, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return false, err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return false, err
	}
	return row.PluginsAutoUpdate, nil
}

// LogLevel returns the stored log level override, or "" when unset.
func (s *Service) LogLevel(ctx context.Context) (string, error) {
	sqlite, err := s.requireDatabase()
	if err != nil {
		return "", err
	}
	row, err := loadInstanceRow(ctx, sqlite.Handle)
	if err != nil {
		return "", err
	}
	return row.LogLevel, nil
}

// PutSettings validates and persists RouterConfiguration to
// instance_settings. One transaction reads the row and upserts the merged
// record through the transaction handle only.
func (s *Service) PutSettings(ctx context.Context, configuration models.RouterConfiguration) error {
	if err := configuration.Validate(); err != nil {
		if s.logger != nil {
			s.logger.Debug("Validate router configuration fails", "error", err)
		}
		return fmt.Errorf("validate router configuration: %w", err)
	}
	sqlite, err := s.requireDatabase()
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("Put settings fails", "error", err)
		}
		return err
	}
	var updatedLogLevel string
	if err := sqlite.Handle.Transaction(func(transaction *gorm.DB) error {
		existing, err := loadInstanceRow(ctx, transaction)
		if err != nil {
			return err
		}
		row := toInstanceRecord(configuration, time.Now().UTC())
		// Clients that do not know a field must not reset it.
		row.TimeZone = existing.TimeZone
		if configuration.TimeZone != nil {
			row.TimeZone = *configuration.TimeZone
		}
		row.WeekStart = existing.WeekStart
		if configuration.WeekStart != nil {
			day, err := calendar.ParseWeekday(*configuration.WeekStart)
			if err != nil {
				return err
			}
			row.WeekStart = int(day)
		}
		row.LogLevel = existing.LogLevel
		if configuration.LogLevel != nil {
			if *configuration.LogLevel == "" {
				row.LogLevel = ""
			} else {
				parsed, err := appconfig.ParseLogLevel(*configuration.LogLevel)
				if err != nil {
					return err
				}
				row.LogLevel = string(parsed)
			}
		}
		updatedLogLevel = row.LogLevel
		if configuration.ProxyMaxChecks == nil {
			row.ProxyMaxChecks = existing.ProxyMaxChecks
		}
		if configuration.ProxyEnabled == nil {
			row.ProxyDisabled = existing.ProxyDisabled
		}
		if configuration.ProxyPoolEnabled == nil {
			row.ProxyPoolDisabled = existing.ProxyPoolDisabled
		}
		if configuration.DirectIPv6 == nil {
			row.DirectIPv6 = existing.DirectIPv6
		}
		if configuration.MaxUploadBytes == nil {
			row.MaxUploadBytes = existing.MaxUploadBytes
			if row.MaxUploadBytes <= 0 {
				row.MaxUploadBytes = models.DefaultMaxUploadBytes
			}
		}
		if configuration.FetchRemoteURLs == nil {
			row.FetchRemoteURLs = existing.FetchRemoteURLs
		}
		if configuration.PluginsAutoUpdate == nil {
			row.PluginsAutoUpdate = existing.PluginsAutoUpdate
		}
		return upsertInstanceRow(ctx, transaction, row)
	}); err != nil {
		translated := db.Translate(err)
		if s.logger != nil {
			s.logger.Debug("Put settings fails", "models_filter", configuration.ModelsFilter, "error", translated)
		}
		return translated
	}
	if configuration.LogLevel != nil {
		s.callbackMu.RLock()
		callback := s.onLogLevel
		s.callbackMu.RUnlock()
		if callback != nil {
			callback(updatedLogLevel)
		}
	}
	if s.logger != nil {
		s.logger.Info("Settings updated", "models_filter", configuration.ModelsFilter, "disable_telemetry", configuration.DisableTelemetry)
	}
	return nil
}

// ─────────────────────────────────────────────
// Internal helpers
// ─────────────────────────────────────────────

func (s *Service) requireDatabase() (*db.Database, error) {
	if s == nil || s.sqlite == nil {
		return nil, fmt.Errorf("config sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.sqlite, nil
}

func (s *Service) requireSettings() (*repository.GormRepository[record.InstanceSetting], error) {
	if s == nil || s.settings == nil {
		return nil, fmt.Errorf("config sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	return s.settings, nil
}

// loadInstanceRow reads row 1 through the transaction handle. A miss returns
// the default row, never a not-found error: writers merge into it.
func loadInstanceRow(ctx context.Context, transaction *gorm.DB) (record.InstanceSetting, error) {
	row, err := query.First[record.InstanceSetting](ctx, transaction, clause.Eq{Column: "id", Value: instanceRowID})
	if err != nil {
		if errors.Is(db.Translate(err), apierrors.ErrNotFound) {
			return record.InstanceSetting{ID: instanceRowID, ModelsFilter: "all", WeekStart: int(time.Monday), MaxUploadBytes: models.DefaultMaxUploadBytes}, nil
		}
		return record.InstanceSetting{}, fmt.Errorf("get instance settings: %w", db.Translate(err))
	}
	return row, nil
}

// upsertInstanceRow writes one row through the transaction handle. The
// conflict target is the primary key column only, so constraint violations
// surface as translated errors instead of overwrites.
func upsertInstanceRow(ctx context.Context, transaction *gorm.DB, row record.InstanceSetting) error {
	if err := query.Create(ctx, transaction, &row, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		return fmt.Errorf("upsert instance settings: %w", db.Translate(err))
	}
	return nil
}

// toInstanceRecord converts the wire type to the persistence row. An empty
// models filter stores as "all": the column is not null and the CHECK
// accepts all, enabled, disabled only.
func toInstanceRecord(configuration models.RouterConfiguration, updatedAt time.Time) record.InstanceSetting {
	filter := configuration.ModelsFilter
	if filter == "" {
		filter = "all"
	}
	row := record.InstanceSetting{
		ID:               instanceRowID,
		DisableTelemetry: configuration.DisableTelemetry,
		ModelsFilter:     filter,
		UpdatedAt:        updatedAt,
	}
	if configuration.ProxyMaxChecks != nil {
		row.ProxyMaxChecks = *configuration.ProxyMaxChecks
	}
	if configuration.ProxyEnabled != nil {
		row.ProxyDisabled = !*configuration.ProxyEnabled
	}
	if configuration.ProxyPoolEnabled != nil {
		row.ProxyPoolDisabled = !*configuration.ProxyPoolEnabled
	}
	if configuration.DirectIPv6 != nil {
		row.DirectIPv6 = *configuration.DirectIPv6
	}
	if configuration.MaxUploadBytes != nil {
		row.MaxUploadBytes = *configuration.MaxUploadBytes
	}
	if configuration.FetchRemoteURLs != nil {
		row.FetchRemoteURLs = *configuration.FetchRemoteURLs
	}
	if configuration.PluginsAutoUpdate != nil {
		row.PluginsAutoUpdate = *configuration.PluginsAutoUpdate
	}
	return row
}

// toRouterConfiguration converts the persistence row to the wire type.
func toRouterConfiguration(row record.InstanceSetting) models.RouterConfiguration {
	maxChecks := row.ProxyMaxChecks
	proxyEnabled := !row.ProxyDisabled
	poolEnabled := !row.ProxyPoolDisabled
	directIPv6 := row.DirectIPv6
	maxUploadBytes := row.MaxUploadBytes
	if maxUploadBytes <= 0 {
		maxUploadBytes = models.DefaultMaxUploadBytes
	}
	fetchRemoteURLs := row.FetchRemoteURLs
	pluginsAutoUpdate := row.PluginsAutoUpdate
	timeZone := row.TimeZone
	weekStart := calendar.WeekdayName(time.Weekday(row.WeekStart))
	logLevel := row.LogLevel
	return models.RouterConfiguration{
		TimeZone:          &timeZone,
		WeekStart:         &weekStart,
		LogLevel:          &logLevel,
		DisableTelemetry:  row.DisableTelemetry,
		ModelsFilter:      row.ModelsFilter,
		ProxyMaxChecks:    &maxChecks,
		ProxyEnabled:      &proxyEnabled,
		ProxyPoolEnabled:  &poolEnabled,
		DirectIPv6:        &directIPv6,
		MaxUploadBytes:    &maxUploadBytes,
		FetchRemoteURLs:   &fetchRemoteURLs,
		PluginsAutoUpdate: &pluginsAutoUpdate,
	}
}
