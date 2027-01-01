package maintenance

import (
	"context"
	"errors"
	"sync"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
)

const (
	// recheckInterval schedules a non-terminal probe failure for the next day.
	recheckInterval = 24 * time.Hour

	// maxRecheckBatch bounds the number of due re-checks run per maintenance tick.
	maxRecheckBatch = 50
)

// recordModelCheck saves a provider-level probe result without a single
// credential scope.
func (s *GormService) recordModelCheck(ctx context.Context, providerID, modelName string, result router.TestResult) {
	if s.modelCatalog == nil {
		return
	}
	if err := s.modelCatalog.SaveModelCheck(ctx, modelinfo.ModelCheckRecord{
		ProviderID: providerID,
		ModelName:  modelName,
		OK:         result.OK,
		LatencyMs:  result.Latency,
		Code:       result.Code,
		Summary:    result.Summary,
		Error:      result.Error,
		CheckedAt:  nowUTC(),
	}); err != nil {
		s.logWarn("Model check state save fails", "provider_id", providerID, "model", providerID+"/"+modelName, "error", err)
	}
}

// ObserveModelCheck records the outcome of any model health check (import,
// failure-triggered, scheduled re-check, or manual dashboard test). Non-terminal
// failures schedule a single next-day re-check; terminal outcomes clear any
// pending re-check.
func (s *GormService) ObserveModelCheck(ctx context.Context, modelID models.ModelId, endpoint string, result router.TestResult) {
	if s.modelCatalog == nil {
		return
	}
	providerID, modelName, err := modelID.Parse()
	if err != nil {
		return
	}
	s.recordModelCheck(ctx, providerID, modelName, result)
	if endpoint == "" {
		endpoint = models.ProbeChat
	}
	if !result.NonTerminalFailure() || !probedEndpoint(endpoint) {
		if clearErr := s.modelCatalog.ClearModelRecheck(ctx, providerID, modelName); clearErr != nil {
			s.logWarn("Model recheck clear fails", "provider_id", providerID, "model", modelID.String(), "error", clearErr)
		}
		return
	}
	enabled, err := s.modelCatalog.IsModelEnabled(ctx, providerID, modelName)
	if err != nil {
		s.logWarn("Model recheck enablement check fails", "provider_id", providerID, "model", modelID.String(), "error", err)
		return
	}
	if !enabled {
		if clearErr := s.modelCatalog.ClearModelRecheck(ctx, providerID, modelName); clearErr != nil {
			s.logWarn("Model recheck clear fails", "provider_id", providerID, "model", modelID.String(), "error", clearErr)
		}
		return
	}
	nextCheckAt := nowUTC().Add(recheckInterval)
	if err := s.modelCatalog.ScheduleModelRecheck(ctx, providerID, modelName, endpoint, result.Code, nextCheckAt); err != nil {
		s.logWarn("Model recheck schedule fails", "provider_id", providerID, "model", modelID.String(), "code", result.Code, "error", err)
		return
	}
	s.logDebug("Scheduled model recheck", "provider_id", providerID, "model", modelID.String(), "endpoint", endpoint, "code", result.Code, "next_check_at", nextCheckAt)
}

func (s *GormService) claimRecheck(providerID, modelName string) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	key := providerID + "\x00" + modelName
	if s.rechecking[key] {
		return false
	}
	s.rechecking[key] = true
	return true
}

func (s *GormService) releaseRecheck(providerID, modelName string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	delete(s.rechecking, providerID+"\x00"+modelName)
}

// runDueModelRechecks probes models whose scheduled re-check time has elapsed.
func (s *GormService) runDueModelRechecks(ctx context.Context) {
	if s.modelCatalog == nil || s.modelProber == nil || s.providerSource == nil {
		return
	}
	due, err := s.modelCatalog.DueModelRechecks(ctx, nowUTC(), maxRecheckBatch)
	if err != nil {
		s.logWarn("Maintenance due model rechecks query fails", "error", err)
		return
	}
	if len(due) == 0 {
		return
	}
	type recheckWork struct {
		item     modelinfo.ModelRecheck
		instance *models.ProviderInstance
	}
	var queue []recheckWork
	for _, item := range due {
		if ctx.Err() != nil {
			return
		}
		instance, lookupErr := s.providerSource.Get(ctx, item.ProviderID)
		if lookupErr != nil {
			if errors.Is(lookupErr, apierrors.ErrNotFound) {
				_ = s.modelCatalog.ClearModelRecheck(ctx, item.ProviderID, item.ModelName)
			} else {
				s.logWarn("Model recheck provider lookup fails", "provider_id", item.ProviderID, "model", item.ProviderID+"/"+item.ModelName, "error", lookupErr)
			}
			continue
		}
		if instance.Disabled {
			continue
		}
		if !probedEndpoint(item.Endpoint) {
			_ = s.modelCatalog.ClearModelRecheck(ctx, item.ProviderID, item.ModelName)
			continue
		}
		enabled, enabledErr := s.modelCatalog.IsModelEnabled(ctx, item.ProviderID, item.ModelName)
		if enabledErr != nil {
			s.logWarn("Model recheck enablement check fails", "provider_id", item.ProviderID, "model", item.ProviderID+"/"+item.ModelName, "error", enabledErr)
			continue
		}
		if !enabled {
			_ = s.modelCatalog.ClearModelRecheck(ctx, item.ProviderID, item.ModelName)
			continue
		}
		if !s.claimRecheck(item.ProviderID, item.ModelName) {
			continue
		}
		queue = append(queue, recheckWork{item: item, instance: instance})
	}
	if len(queue) == 0 {
		return
	}
	var waitGroup sync.WaitGroup
	var disabledProvidersMutex sync.Mutex
	disabledProviders := map[string]bool{}
	semaphore := make(chan struct{}, maxProbeWorkers)
loop:
	for index, work := range queue {
		select {
		case <-ctx.Done():
			for _, unstarted := range queue[index:] {
				s.releaseRecheck(unstarted.item.ProviderID, unstarted.item.ModelName)
			}
			break loop
		case semaphore <- struct{}{}:
		}
		waitGroup.Add(1)
		go func(work recheckWork) {
			defer waitGroup.Done()
			defer func() { <-semaphore }()
			defer s.releaseRecheck(work.item.ProviderID, work.item.ModelName)

			modelID := work.item.ProviderID + "/" + work.item.ModelName
			s.mutex.Lock()
			s.modelChecks[modelID] = time.Now()
			s.mutex.Unlock()

			result := s.modelProber.TestModel(ctx, models.ModelId(modelID), work.item.Endpoint)
			if ctx.Err() != nil {
				return
			}
			s.recordModelCheck(ctx, work.item.ProviderID, work.item.ModelName, result)
			switch {
			case result.OK:
				if clearErr := s.modelCatalog.ClearModelRecheck(ctx, work.item.ProviderID, work.item.ModelName); clearErr != nil {
					s.logWarn("Model recheck clear fails", "provider_id", work.item.ProviderID, "model", modelID, "error", clearErr)
					return
				}
				s.logInfo("Scheduled model recheck succeeded", "provider_id", work.item.ProviderID, "model", modelID)
			case result.ModelUnavailable():
				if clearErr := s.modelCatalog.ClearModelRecheck(ctx, work.item.ProviderID, work.item.ModelName); clearErr != nil {
					s.logWarn("Model recheck clear fails", "provider_id", work.item.ProviderID, "model", modelID, "error", clearErr)
				}
				if disableFailedModels(work.instance) {
					if disableErr := s.disableUnavailableModel(ctx, work.item.ProviderID, work.item.ModelName, "model_recheck"); disableErr != nil {
						s.logError("Model recheck disable fails", "provider_id", work.item.ProviderID, "model", modelID, "error", disableErr)
						return
					}
					disabledProvidersMutex.Lock()
					disabledProviders[work.item.ProviderID] = true
					disabledProvidersMutex.Unlock()
				}
			case result.NonTerminalFailure():
				nextCheckAt := nowUTC().Add(recheckInterval)
				if reschedErr := s.modelCatalog.RescheduleModelRecheck(
					ctx,
					work.item.ProviderID,
					work.item.ModelName,
					work.item.Endpoint,
					result.Code,
					work.item.UpdatedAt,
					nextCheckAt,
				); reschedErr != nil {
					s.logWarn("Model recheck reschedule fails", "provider_id", work.item.ProviderID, "model", modelID, "error", reschedErr)
					return
				}
				s.logDebug("Rescheduled model recheck", "provider_id", work.item.ProviderID, "model", modelID, "code", result.Code, "next_check_at", nextCheckAt)
			default:
				if clearErr := s.modelCatalog.ClearModelRecheck(ctx, work.item.ProviderID, work.item.ModelName); clearErr != nil {
					s.logWarn("Model recheck clear fails", "provider_id", work.item.ProviderID, "model", modelID, "error", clearErr)
				}
			}
		}(work)
	}
	waitGroup.Wait()
	for providerID := range disabledProviders {
		s.syncVirtualModels(ctx, providerID)
	}
}
