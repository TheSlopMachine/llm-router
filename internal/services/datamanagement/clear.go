package datamanagement

import (
	"context"
	stdErrors "errors"
	"fmt"
	"strings"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
)

// ClearCategory is one user-facing category that selective data clearing can wipe.
type ClearCategory string

const (
	ClearTokens        ClearCategory = "tokens"
	ClearCredentials   ClearCategory = "credentials"
	ClearVirtualModels ClearCategory = "virtual_models"
	ClearProviders     ClearCategory = "providers"
	ClearPlugins       ClearCategory = "plugins"
	ClearProxy         ClearCategory = "proxy"
	ClearBudgets       ClearCategory = "budgets"
	ClearMetrics       ClearCategory = "metrics"
	ClearEvents        ClearCategory = "events"
)

// clearCategoryOrder defines the display order of selective clear rows.
var clearCategoryOrder = []ClearCategory{
	ClearTokens,
	ClearCredentials,
	ClearVirtualModels,
	ClearProviders,
	ClearPlugins,
	ClearProxy,
	ClearBudgets,
	ClearMetrics,
	ClearEvents,
}

// ClearStats is the record count of one clearable category.
type ClearStats struct {
	Category ClearCategory `json:"category"`
	Count    int           `json:"count"`
}

func (s *GormService) clearCategoryAvailable(category ClearCategory) bool {
	switch category {
	case ClearPlugins:
		return s.dependencies.Plugins != nil && s.dependencies.Repositories != nil
	case ClearProxy:
		return s.dependencies.Proxy != nil
	case ClearBudgets:
		return s.dependencies.Budgets != nil
	case ClearMetrics:
		return s.dependencies.Metrics != nil
	case ClearEvents:
		return s.dependencies.Events != nil
	default:
		return true
	}
}

// ClearStats counts the records of every available clearable category.
func (s *GormService) ClearStats(ctx context.Context) ([]ClearStats, error) {
	statistics := make([]ClearStats, 0, len(clearCategoryOrder))
	add := func(category ClearCategory, count int, err error) error {
		if err != nil {
			s.log().Error("Clear category count fails", "subsystem", string(category), "error", err)
			return fmt.Errorf("count %s: %w", category, err)
		}
		statistics = append(statistics, ClearStats{Category: category, Count: count})
		return nil
	}

	for _, category := range clearCategoryOrder {
		if !s.clearCategoryAvailable(category) {
			continue
		}
		switch category {
		case ClearTokens:
			tokens, err := s.dependencies.Tokens.List(ctx)
			if err := add(category, len(tokens), err); err != nil {
				return nil, err
			}
		case ClearCredentials:
			active, err := s.dependencies.Credentials.ListAll(ctx)
			if err != nil {
				return nil, add(category, 0, err)
			}
			orphans, err := s.dependencies.Credentials.ListOrphans(ctx)
			if err := add(category, len(active)+len(orphans), err); err != nil {
				return nil, err
			}
		case ClearVirtualModels:
			manual, err := s.manualVirtualModels(ctx)
			if err := add(category, len(manual), err); err != nil {
				return nil, err
			}
		case ClearProviders:
			providers, err := s.exportedProviders(ctx)
			if err := add(category, len(providers), err); err != nil {
				return nil, err
			}
		case ClearPlugins:
			plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
			if err != nil {
				return nil, add(category, 0, err)
			}
			repositories, err := s.dependencies.Repositories.List()
			if err != nil {
				return nil, add(category, 0, err)
			}
			customRepositories := 0
			for _, repository := range repositories {
				if !repository.Builtin {
					customRepositories++
				}
			}
			if err := add(category, len(plugins)+customRepositories, nil); err != nil {
				return nil, err
			}
		case ClearProxy:
			pools, _, err := s.dependencies.Proxy.DataCounts(ctx)
			if err := add(category, pools, err); err != nil {
				return nil, err
			}
		case ClearBudgets:
			if err := add(category, len(s.dependencies.Budgets.List()), nil); err != nil {
				return nil, err
			}
		case ClearMetrics:
			count, err := s.dependencies.Metrics.CountBuckets(ctx)
			if err := add(category, int(count), err); err != nil {
				return nil, err
			}
		case ClearEvents:
			count, err := s.dependencies.Events.Count(ctx)
			if err := add(category, int(count), err); err != nil {
				return nil, err
			}
		}
	}
	return statistics, nil
}

// Clear deletes every record of one category.
func (s *GormService) Clear(ctx context.Context, category ClearCategory) error {
	if !isKnownClearCategory(category) {
		return fmt.Errorf("category %q cannot be cleared: %w", category, apierrors.ErrInvalidInput)
	}
	if !s.clearCategoryAvailable(category) {
		return fmt.Errorf("%s: %w", category, errSectionUnavailable)
	}
	var err error
	switch category {
	case ClearTokens:
		err = s.clearTokens(ctx)
	case ClearCredentials:
		err = s.clearCredentials(ctx)
	case ClearVirtualModels:
		err = s.clearVirtualModels(ctx)
	case ClearProviders:
		err = stdErrors.Join(s.deleteProviders(ctx), s.restoreDefaultProviders(ctx))
	case ClearPlugins:
		err = s.clearPlugins(ctx)
	case ClearProxy:
		err = s.dependencies.Proxy.ClearPools(ctx)
	case ClearBudgets:
		err = s.dependencies.Budgets.Clear(ctx)
	case ClearMetrics:
		err = s.clearMetrics(ctx)
	case ClearEvents:
		err = s.dependencies.Events.Clear(ctx)
	}
	if err != nil {
		s.log().Error("Clear category fails", "subsystem", string(category), "error", err)
		return err
	}
	s.log().Info("Clear category completed", "subsystem", string(category))
	return nil
}

func isKnownClearCategory(category ClearCategory) bool {
	for _, candidate := range clearCategoryOrder {
		if candidate == category {
			return true
		}
	}
	return false
}

func (s *GormService) clearTokens(ctx context.Context) error {
	tokens, err := s.dependencies.Tokens.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, tokenRecord := range tokens {
		if err := s.dependencies.Tokens.Delete(ctx, tokenRecord.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete token %s: %w", tokenRecord.ID, err))
		}
	}
	return stdErrors.Join(errs...)
}

func (s *GormService) clearCredentials(ctx context.Context) error {
	active, err := s.dependencies.Credentials.ListAll(ctx)
	if err != nil {
		return err
	}
	orphans, err := s.dependencies.Credentials.ListOrphans(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range active {
		if err := s.dependencies.Credentials.Delete(ctx, entry.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete credential %s: %w", entry.ID, err))
		}
	}
	for _, orphan := range orphans {
		if err := s.dependencies.Credentials.DeleteOrphan(ctx, orphan.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete orphan credential %s: %w", orphan.ID, err))
		}
	}
	return stdErrors.Join(errs...)
}

func (s *GormService) clearVirtualModels(ctx context.Context) error {
	manual, err := s.manualVirtualModels(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, virtualModel := range manual {
		if err := s.dependencies.Virtual.Delete(ctx, virtualModel.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete virtual model %s: %w", virtualModel.ID, err))
		}
	}
	return stdErrors.Join(errs...)
}

func (s *GormService) deleteProviders(ctx context.Context) error {
	providers, err := s.exportedProviders(ctx)
	if err != nil {
		return err
	}
	var errs []error
	var offered []string
	for _, instance := range providers {
		if err := s.deleteProviderData(ctx, instance.ID); err != nil {
			if stdErrors.Is(err, apierrors.ErrProviderOfferedByNetwork) {
				offered = append(offered, instance.ID)
				continue
			}
			errs = append(errs, fmt.Errorf("delete provider %s: %w", instance.ID, err))
		}
	}
	if len(offered) > 0 {
		errs = append(errs, fmt.Errorf("providers offered by network were kept: %s: %w", strings.Join(offered, ", "), apierrors.ErrProviderOfferedByNetwork))
	}
	return stdErrors.Join(errs...)
}

// clearPlugins deletes every plugin and every custom repository. Installed
// plugin deletes keep provider credentials as orphans for reinstall.
func (s *GormService) clearPlugins(ctx context.Context) error {
	plugins, err := s.dependencies.Plugins.ListSQLite(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, plugin := range plugins {
		if err := s.dependencies.Plugins.DeleteSQLite(ctx, plugin.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete plugin %s: %w", plugin.ID, err))
		}
	}
	repositories, err := s.dependencies.Repositories.List()
	if err != nil {
		return stdErrors.Join(append(errs, err)...)
	}
	for _, repository := range repositories {
		if repository.Builtin {
			continue
		}
		if err := s.dependencies.Repositories.Remove(repository.ID); err != nil {
			errs = append(errs, fmt.Errorf("remove repository %s: %w", repository.ID, err))
		}
	}
	return stdErrors.Join(errs...)
}

func (s *GormService) clearMetrics(ctx context.Context) error {
	if err := s.dependencies.Metrics.Clear(ctx); err != nil {
		return err
	}
	if s.dependencies.Budgets != nil {
		if err := s.dependencies.Budgets.Refresh(ctx); err != nil {
			return fmt.Errorf("refresh budgets after metrics clear: %w", err)
		}
	}
	return nil
}
