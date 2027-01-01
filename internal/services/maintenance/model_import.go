package maintenance

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
)

// maxProbeWorkers bounds the concurrent model probes of one import.
const maxProbeWorkers = 4

// ModelCatalog is the modelinfo surface model sync, import, and re-checks need.
type ModelCatalog interface {
	MergedView(ctx context.Context, providerID string) ([]modelinfo.ModelView, error)
	Refresh(ctx context.Context, providerID string) ([]models.ModelInfo, error)
	ImportedModels(ctx context.Context, providerID string) (map[string]bool, error)
	RecordImports(ctx context.Context, providerID string, modelNames []string) error
	DisableModel(ctx context.Context, providerID, modelName string) error
	IsModelEnabled(ctx context.Context, providerID, modelName string) (bool, error)
	ScheduleModelRecheck(ctx context.Context, providerID, modelName, endpoint, code string, nextCheckAt time.Time) error
	RescheduleModelRecheck(ctx context.Context, providerID, modelName, endpoint, code string, expectedUpdatedAt, nextCheckAt time.Time) error
	ClearModelRecheck(ctx context.Context, providerID, modelName string) error
	DueModelRechecks(ctx context.Context, now time.Time, limit int) ([]modelinfo.ModelRecheck, error)
	SaveModelCheck(ctx context.Context, check modelinfo.ModelCheckRecord) error
}

// ModelProber verifies one model. The router service satisfies it.
type ModelProber interface {
	TestModel(ctx context.Context, modelID models.ModelId, endpoint string) router.TestResult
}

var (
	_ ModelCatalog         = (*modelinfo.GormService)(nil)
	_ ModelProber          = (*router.Service)(nil)
	_ router.ModelVerifier = (*GormService)(nil)
)

// ModelImport is the outcome of one model import: the merged model list,
// the probe result of every newly imported model that was tested, and the
// models the import disabled.
type ModelImport struct {
	Models   []modelinfo.ModelView        `json:"models"`
	Checks   map[string]router.TestResult `json:"checks"`
	Disabled []string                     `json:"disabled"`
}

// SetModelProber wires the probe that tests newly imported models.
func (s *GormService) SetModelProber(prober ModelProber) {
	s.modelProber = prober
}

// ImportModels fetches the provider's model list again, tests the models
// that are new to it, then rebuilds its managed virtual models. A failed
// fetch keeps the previous list and returns the error.
func (s *GormService) ImportModels(ctx context.Context, providerID string) (ModelImport, error) {
	if s.modelCatalog == nil {
		return ModelImport{}, fmt.Errorf("model import: model catalog not configured")
	}
	instance, err := s.providerSource.Get(ctx, providerID)
	if err != nil {
		return ModelImport{}, err
	}
	if _, err := s.modelCatalog.Refresh(ctx, providerID); err != nil {
		return ModelImport{}, err
	}
	views, err := s.modelCatalog.MergedView(ctx, providerID)
	if err != nil {
		return ModelImport{}, err
	}
	if views == nil {
		views = []modelinfo.ModelView{}
	}
	checks, disabled, err := s.importNewModels(ctx, instance, views)
	if err != nil {
		return ModelImport{}, err
	}
	s.syncVirtualModels(ctx, providerID)
	return ModelImport{Models: views, Checks: checks, Disabled: disabled}, nil
}

// importLock returns the mutex that serializes imports of one provider, so
// a tick and a manual import never probe the same models twice.
func (s *GormService) importLock(providerID string) *sync.Mutex {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	lock, ok := s.importLocks[providerID]
	if !ok {
		lock = &sync.Mutex{}
		s.importLocks[providerID] = lock
	}
	return lock
}

// importNewModels handles the listed local models that no import handled
// yet.
// With test_imported_models on, it probes each enabled one, except priced
// image and video generations. With disable_failed_models on, it disables
// the models the probe reports unavailable and marks them in views. Every
// new model is then recorded, so the next import skips it.
func (s *GormService) importNewModels(ctx context.Context, instance *models.ProviderInstance, views []modelinfo.ModelView) (map[string]router.TestResult, []string, error) {
	lock := s.importLock(instance.ID)
	lock.Lock()
	defer lock.Unlock()

	checks := map[string]router.TestResult{}
	disabled := []string{}
	imported, err := s.modelCatalog.ImportedModels(ctx, instance.ID)
	if err != nil {
		return nil, nil, err
	}
	var fresh []string
	var probes []modelinfo.ModelView
	for _, view := range views {
		// A model only peers offer is theirs to check: a probe would spend
		// their limits.
		if view.Custom || !view.Local || imported[view.Name] {
			continue
		}
		fresh = append(fresh, view.Name)
		if view.Disabled || !probedEndpoint(view.ProbeEndpoint) {
			continue
		}
		probes = append(probes, view)
	}
	if len(fresh) == 0 {
		return checks, disabled, nil
	}
	if enabled, _ := instance.Config["test_imported_models"].(bool); enabled && len(probes) > 0 {
		if s.modelProber == nil {
			return nil, nil, fmt.Errorf("model import: model prober not configured")
		}
		checks = s.probeModels(ctx, instance.ID, probes)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if disableFailedModels(instance) {
			for index := range views {
				name := views[index].Name
				if _, probed := checks[name]; !probed || !checks[name].ModelUnavailable() {
					continue
				}
				if err := s.disableUnavailableModel(ctx, instance.ID, name, "model_import"); err != nil {
					return nil, nil, err
				}
				views[index].Disabled = true
				disabled = append(disabled, name)
			}
		}
		for _, view := range probes {
			if result, probed := checks[view.Name]; probed {
				s.ObserveModelCheck(ctx, models.ModelId(instance.ID+"/"+view.Name), view.ProbeEndpoint, result)
			}
		}
	}
	if err := s.modelCatalog.RecordImports(ctx, instance.ID, fresh); err != nil {
		return nil, nil, err
	}
	s.logInfo("Model import completed", "provider_id", instance.ID, "count", len(fresh))
	return checks, disabled, nil
}

// probeModels tests the models through a bounded worker pool. A cancelled
// context stops launching new probes.
func (s *GormService) probeModels(ctx context.Context, providerID string, probes []modelinfo.ModelView) map[string]router.TestResult {
	checks := make(map[string]router.TestResult, len(probes))
	var checksMutex sync.Mutex
	var waitGroup sync.WaitGroup
	semaphore := make(chan struct{}, maxProbeWorkers)
	for _, view := range probes {
		select {
		case <-ctx.Done():
			waitGroup.Wait()
			return checks
		case semaphore <- struct{}{}:
		}
		waitGroup.Add(1)
		go func(view modelinfo.ModelView) {
			defer waitGroup.Done()
			defer func() { <-semaphore }()
			result := s.modelProber.TestModel(ctx, models.ModelId(providerID+"/"+view.Name), view.ProbeEndpoint)
			checksMutex.Lock()
			checks[view.Name] = result
			checksMutex.Unlock()
		}(view)
	}
	waitGroup.Wait()
	return checks
}

// syncVirtualModels rebuilds the provider's managed virtual models from the
// cached list. A failure logs: the model list itself is already stored.
func (s *GormService) syncVirtualModels(ctx context.Context, providerID string) {
	if s.virtualSyncer == nil {
		s.logDebug("Maintenance virtual syncer missing, skipping rebuild", "provider_id", providerID)
		return
	}
	if _, err := s.virtualSyncer.SyncProviderModels(ctx, providerID); err != nil {
		s.logWarn("Maintenance virtual models sync fails", "provider_id", providerID, "error", err)
		return
	}
	s.logDebug("Maintenance virtual models sync completed", "provider_id", providerID)
}
