package maintenance

import (
	"context"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// modelCheckCooldown spaces the checks of one model that client requests
// fail on: a check_model probe may spend a generation on every key. It also
// covers a check in flight, which the probe timeout keeps far shorter.
const modelCheckCooldown = 5 * time.Minute

// pruneModelChecks drops check times past the cooldown. Failed client
// requests name any model id, so without it every id stays.
func (s *GormService) pruneModelChecks(now time.Time) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for modelID, checkedAt := range s.modelChecks {
		if now.Sub(checkedAt) >= modelCheckCooldown {
			delete(s.modelChecks, modelID)
		}
	}
}

// disableFailedModels reports the provider disable_failed_models switch.
// The provider service composes its default; a value that is not a boolean
// reads off.
func disableFailedModels(instance *models.ProviderInstance) bool {
	enabled, _ := instance.Config["disable_failed_models"].(bool)
	return enabled
}

// probedEndpoint reports whether a model check may probe the endpoint.
// Image and video probes are priced generations, so they never run
// unasked.
func probedEndpoint(endpoint string) bool {
	return endpoint != models.ProbeImage && endpoint != models.ProbeVideo
}

// disableUnavailableModel disables a model its probe reported unavailable.
func (s *GormService) disableUnavailableModel(ctx context.Context, providerID, modelName, operation string) error {
	if err := s.modelCatalog.DisableModel(ctx, providerID, modelName); err != nil {
		return err
	}
	s.logWarn("Disabling unavailable model", "provider_id", providerID, "model", providerID+"/"+modelName, "operation", operation)
	return nil
}

// SuspectModel checks, detached, a local model that a client request
// failed on. With disable_failed_models on, a probe that reports the model
// unavailable disables it. A model checks at most once per cooldown, and
// image and video models never. Never blocks and never fails the caller.
func (s *GormService) SuspectModel(providerID, modelName, endpoint string) {
	modelID := providerID + "/" + modelName
	if s.modelCatalog == nil || s.modelProber == nil {
		s.logDebug("Model check dependencies missing, skipping check", "provider_id", providerID, "model", modelID)
		return
	}
	if !probedEndpoint(endpoint) {
		s.logDebug("Model check skips priced endpoint", "provider_id", providerID, "model", modelID, "endpoint", endpoint)
		return
	}
	s.mutex.Lock()
	if last, checked := s.modelChecks[modelID]; checked && time.Since(last) < modelCheckCooldown {
		s.mutex.Unlock()
		s.logDebug("Model check cooldown active, skipping check", "provider_id", providerID, "model", modelID)
		return
	}
	s.modelChecks[modelID] = time.Now()
	s.mutex.Unlock()
	go s.checkModel(providerID, modelName, endpoint)
}

// checkModel probes one suspect model and disables it on an unavailable
// verdict while the provider switch is on. The switch reads before the
// probe, so a provider with it off spends nothing.
func (s *GormService) checkModel(providerID, modelName, endpoint string) {
	ctx := context.Background()
	modelID := providerID + "/" + modelName
	instance, err := s.providerSource.Get(ctx, providerID)
	if err != nil {
		s.logWarn("Model check provider lookup fails, keeping model", "provider_id", providerID, "model", modelID, "error", err)
		return
	}
	if !disableFailedModels(instance) {
		s.logDebug("Model check automation off, keeping model", "provider_id", providerID, "model", modelID)
		return
	}
	result := s.modelProber.TestModel(ctx, models.ModelId(modelID), endpoint)
	if !result.ModelUnavailable() {
		s.ObserveModelCheck(ctx, models.ModelId(modelID), endpoint, result)
		s.logDebug("Model check keeps model", "provider_id", providerID, "model", modelID, "code", result.Code)
		return
	}
	if err := s.disableUnavailableModel(ctx, providerID, modelName, "model_check"); err != nil {
		s.logError("Model check disable fails", "provider_id", providerID, "model", modelID, "error", err)
		return
	}
	s.ObserveModelCheck(ctx, models.ModelId(modelID), endpoint, result)
	s.syncVirtualModels(ctx, providerID)
}
