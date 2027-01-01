package dashboard

import (
	"context"
	"slices"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
)

// Model status states returned by dashboard model listing endpoints.
const (
	modelStatusHealthy     = "healthy"
	modelStatusLimited     = "limited"
	modelStatusUnavailable = "unavailable"
	modelStatusFailed      = "failed"
	modelStatusSkipped     = "skipped"
	modelStatusUnchecked   = "unchecked"
)

// ModelAccountStatus describes a model's live state for a single account or
// aggregated across all enabled accounts that own the model.
type ModelAccountStatus struct {
	State               string     `json:"state" enums:"healthy,limited,unavailable,failed,skipped,unchecked"`
	LatencyMs           int64      `json:"latency_ms,omitempty"`
	Code                string     `json:"code,omitempty"`
	Summary             string     `json:"summary,omitempty"`
	Error               string     `json:"error,omitempty"`
	CheckedAt           *time.Time `json:"checked_at,omitempty"`
	Until               *time.Time `json:"until,omitempty"`
	TotalAccounts       int        `json:"total_accounts,omitempty"`
	AvailableAccounts   int        `json:"available_accounts,omitempty"`
	UnavailableAccounts int        `json:"unavailable_accounts,omitempty"`
	LimitedAccounts     int        `json:"limited_accounts,omitempty"`
}

// providerModelView is a provider model merged with admin overrides and its
// account-scoped or aggregated availability status.
type providerModelView struct {
	modelinfo.ModelView
	Status ModelAccountStatus `json:"status"`
}

type exhaustedMeterEntry struct {
	scope        string
	credentialID string
	model        string
	group        string
	title        string
	until        *time.Time
}

type modelStatusInputs struct {
	enabledCredentials []string
	credentialSet      map[string]bool
	modelCredentials   map[string][]string
	blocksByCredential map[string][]luaplugin.Block
	exhaustedMeters    []exhaustedMeterEntry
	checksByKey        map[modelCheckKey]modelinfo.ModelCheckRecord
}

type modelCheckKey struct {
	modelName    string
	credentialID string
}

func isLimitedCode(code string) bool {
	return code == "rate_limit" || code == "insufficient_quota"
}

func isUnavailableCheckCode(code string) bool {
	return code == "model_unavailable" || code == "not_found"
}

func isQuotaCheckCode(code string) bool {
	return code == "quota_exceeded" || code == "rate_limit"
}

func isSkippedCheckCode(code string) bool {
	return code == "skipped" || code == "unsupported"
}

func blockCoversModel(block luaplugin.Block, modelName, group string) bool {
	return (block.Model == "" || block.Model == modelName) && (block.Group == "" || block.Group == group)
}

func meterCoversModel(entry exhaustedMeterEntry, credentialID, modelName, group string) bool {
	switch entry.scope {
	case "provider":
		return true
	case "credential":
		return entry.credentialID == credentialID
	case "model":
		return entry.model == modelName
	case "credential_model":
		return entry.credentialID == credentialID && entry.model == modelName
	case "group":
		return entry.credentialID == credentialID && group != "" && entry.group == group
	default:
		return false
	}
}

func (h *Handler) loadModelStatusInputs(ctx context.Context, providerID, typeKey, singleCredentialID, locale string) modelStatusInputs {
	inputs := modelStatusInputs{
		credentialSet:      map[string]bool{},
		blocksByCredential: map[string][]luaplugin.Block{},
		checksByKey:        map[modelCheckKey]modelinfo.ModelCheckRecord{},
	}
	if h.gormCredentialService != nil {
		if singleCredentialID != "" {
			inputs.enabledCredentials = []string{singleCredentialID}
			inputs.credentialSet[singleCredentialID] = true
		} else if credentials, err := h.gormCredentialService.ListByProvider(ctx, providerID); err == nil {
			for _, cred := range credentials {
				if !cred.Disabled {
					inputs.enabledCredentials = append(inputs.enabledCredentials, cred.ID)
					inputs.credentialSet[cred.ID] = true
				}
			}
		}
	}
	if h.luaService != nil && h.luaService.ModelsPerCredential(typeKey) {
		inputs.modelCredentials = h.luaService.ModelCredentials(providerID)
	}
	if h.metersService != nil {
		for _, credentialID := range inputs.enabledCredentials {
			inputs.blocksByCredential[credentialID] = h.metersService.Blocks(providerID, credentialID)
		}
		if statuses, err := h.metersService.Statuses(ctx, providerID); err == nil {
			var plugin *luaplugin.Descriptor
			if h.luaService != nil {
				if record, _, err := h.luaService.ProviderDescriptor(typeKey); err == nil {
					plugin = record.Descriptor
				}
			}
			for _, status := range statuses {
				if status.Definition.Exhaust != "skip" {
					continue
				}
				title := status.Definition.Key
				if plugin != nil {
					if translated := plugin.Translate(status.Definition.Title, locale); translated != "" {
						title = translated
					}
				}
				for _, scope := range status.Scopes {
					if !scope.Exhausted {
						continue
					}
					until := scope.ClosedUntil
					if until == nil {
						until = scope.ResetsAt
					}
					inputs.exhaustedMeters = append(inputs.exhaustedMeters, exhaustedMeterEntry{
						scope:        status.Definition.Scope,
						credentialID: scope.CredentialID,
						model:        scope.Model,
						group:        scope.Group,
						title:        title,
						until:        until,
					})
				}
			}
		}
	}
	if h.gormModelInfoService != nil {
		if checks, err := h.gormModelInfoService.ListModelChecks(ctx, providerID); err == nil {
			for _, check := range checks {
				inputs.checksByKey[modelCheckKey{modelName: check.ModelName, credentialID: check.CredentialID}] = check
			}
		}
	}
	return inputs
}

func (inputs modelStatusInputs) ownersOf(modelName string) []string {
	if inputs.modelCredentials == nil {
		return inputs.enabledCredentials
	}
	listed := inputs.modelCredentials[modelName]
	owners := make([]string, 0, len(listed))
	for _, id := range listed {
		if inputs.credentialSet[id] {
			owners = append(owners, id)
		}
	}
	return owners
}

func (inputs modelStatusInputs) statusFromCheck(check modelinfo.ModelCheckRecord) ModelAccountStatus {
	checkedAt := check.CheckedAt
	status := ModelAccountStatus{
		LatencyMs: check.LatencyMs,
		Code:      check.Code,
		Summary:   check.Summary,
		Error:     check.Error,
		CheckedAt: &checkedAt,
	}
	switch {
	case check.OK:
		status.State = modelStatusHealthy
	case isUnavailableCheckCode(check.Code):
		status.State = modelStatusUnavailable
	case isQuotaCheckCode(check.Code):
		status.State = modelStatusLimited
	case isSkippedCheckCode(check.Code):
		status.State = modelStatusSkipped
	default:
		status.State = modelStatusFailed
	}
	return status
}

func (inputs modelStatusInputs) statusForCredential(modelName, group, credentialID string) ModelAccountStatus {
	var unavailableBlock *luaplugin.Block
	var limitedBlock *luaplugin.Block
	for index := range inputs.blocksByCredential[credentialID] {
		block := &inputs.blocksByCredential[credentialID][index]
		if !blockCoversModel(*block, modelName, group) {
			continue
		}
		if isLimitedCode(block.Code) {
			if limitedBlock == nil || block.Until.After(limitedBlock.Until) {
				limitedBlock = block
			}
			continue
		}
		// Terminal/unavailable blocks outrank transient rate limits on the same account.
		if unavailableBlock == nil || block.Until.After(unavailableBlock.Until) {
			unavailableBlock = block
		}
	}
	if unavailableBlock != nil {
		until := unavailableBlock.Until
		return ModelAccountStatus{
			State:   modelStatusUnavailable,
			Code:    unavailableBlock.Code,
			Summary: unavailableBlock.Reason,
			Error:   unavailableBlock.Reason,
			Until:   &until,
		}
	}
	if limitedBlock != nil {
		until := limitedBlock.Until
		return ModelAccountStatus{
			State:   modelStatusLimited,
			Code:    limitedBlock.Code,
			Summary: limitedBlock.Reason,
			Error:   limitedBlock.Reason,
			Until:   &until,
		}
	}
	var chosenMeter *exhaustedMeterEntry
	for index := range inputs.exhaustedMeters {
		entry := &inputs.exhaustedMeters[index]
		if !meterCoversModel(*entry, credentialID, modelName, group) {
			continue
		}
		if chosenMeter == nil || (entry.until != nil && (chosenMeter.until == nil || entry.until.After(*chosenMeter.until))) {
			chosenMeter = entry
		}
	}
	if chosenMeter != nil {
		return ModelAccountStatus{
			State:   modelStatusLimited,
			Code:    "insufficient_quota",
			Summary: chosenMeter.title,
			Error:   chosenMeter.title,
			Until:   chosenMeter.until,
		}
	}
	if check, ok := inputs.checksByKey[modelCheckKey{modelName: modelName, credentialID: credentialID}]; ok {
		return inputs.statusFromCheck(check)
	}
	return ModelAccountStatus{State: modelStatusUnchecked}
}

func earlierTime(current, candidate *time.Time) *time.Time {
	if candidate == nil {
		return current
	}
	if current == nil || candidate.Before(*current) {
		copied := *candidate
		return &copied
	}
	return current
}

func (inputs modelStatusInputs) aggregateStatus(modelName, group string) ModelAccountStatus {
	owners := inputs.ownersOf(modelName)
	if len(owners) == 0 {
		if check, ok := inputs.checksByKey[modelCheckKey{modelName: modelName, credentialID: ""}]; ok {
			return inputs.statusFromCheck(check)
		}
		return ModelAccountStatus{State: modelStatusUnchecked}
	}
	healthyCount, unavailableCount, limitedCount, failedCount, skippedCount := 0, 0, 0, 0, 0
	var bestHealthy *ModelAccountStatus
	var chosenUnavailable *ModelAccountStatus
	var chosenLimited *ModelAccountStatus
	var chosenFailed *ModelAccountStatus
	var chosenSkipped *ModelAccountStatus
	for _, credentialID := range owners {
		status := inputs.statusForCredential(modelName, group, credentialID)
		switch status.State {
		case modelStatusHealthy:
			healthyCount++
			if bestHealthy == nil || status.LatencyMs < bestHealthy.LatencyMs {
				copyStatus := status
				bestHealthy = &copyStatus
			}
		case modelStatusUnavailable:
			unavailableCount++
			if chosenUnavailable == nil {
				copyStatus := status
				chosenUnavailable = &copyStatus
			} else {
				chosenUnavailable.Until = earlierTime(chosenUnavailable.Until, status.Until)
			}
		case modelStatusLimited:
			limitedCount++
			if chosenLimited == nil {
				copyStatus := status
				chosenLimited = &copyStatus
			} else {
				chosenLimited.Until = earlierTime(chosenLimited.Until, status.Until)
			}
		case modelStatusFailed:
			failedCount++
			if chosenFailed == nil || (status.CheckedAt != nil && (chosenFailed.CheckedAt == nil || status.CheckedAt.After(*chosenFailed.CheckedAt))) {
				copyStatus := status
				chosenFailed = &copyStatus
			}
		case modelStatusSkipped:
			skippedCount++
			if chosenSkipped == nil || (status.CheckedAt != nil && (chosenSkipped.CheckedAt == nil || status.CheckedAt.After(*chosenSkipped.CheckedAt))) {
				copyStatus := status
				chosenSkipped = &copyStatus
			}
		}
	}
	total := len(owners)
	withCounts := func(result ModelAccountStatus) ModelAccountStatus {
		result.TotalAccounts = total
		result.AvailableAccounts = healthyCount
		result.UnavailableAccounts = unavailableCount
		result.LimitedAccounts = limitedCount
		return result
	}
	switch {
	case unavailableCount == total && chosenUnavailable != nil:
		return withCounts(*chosenUnavailable)
	case healthyCount > 0 && bestHealthy != nil:
		return withCounts(*bestHealthy)
	case unavailableCount+limitedCount == total && chosenLimited != nil:
		return withCounts(*chosenLimited)
	case failedCount > 0 && unavailableCount+limitedCount+failedCount+skippedCount == total && chosenFailed != nil:
		return withCounts(*chosenFailed)
	case skippedCount > 0 && unavailableCount+limitedCount+failedCount+skippedCount == total && chosenSkipped != nil:
		return withCounts(*chosenSkipped)
	default:
		if check, ok := inputs.checksByKey[modelCheckKey{modelName: modelName, credentialID: ""}]; ok {
			result := inputs.statusFromCheck(check)
			// Avoid reporting "0/N accounts" on a provider-level healthy check
			// when no credential has an individual check or block yet.
			if healthyCount == 0 && result.State == modelStatusHealthy {
				return result
			}
			return withCounts(result)
		}
		return withCounts(ModelAccountStatus{State: modelStatusUnchecked})
	}
}

func (h *Handler) resolveProviderModelStatuses(ctx context.Context, providerID, typeKey, singleCredentialID, locale string, views []modelinfo.ModelView) map[string]ModelAccountStatus {
	inputs := h.loadModelStatusInputs(ctx, providerID, typeKey, singleCredentialID, locale)
	statuses := make(map[string]ModelAccountStatus, len(views))
	for _, view := range views {
		group := view.MeterGroup
		if group == "" && h.luaService != nil {
			group = h.luaService.ModelGroup(providerID, view.Name)
		}
		if singleCredentialID != "" {
			statuses[view.Name] = inputs.statusForCredential(view.Name, group, singleCredentialID)
		} else {
			statuses[view.Name] = inputs.aggregateStatus(view.Name, group)
		}
	}
	return statuses
}

func (h *Handler) filterProviderModelViewsForCredential(providerID, typeKey, credentialID string, views []modelinfo.ModelView) []modelinfo.ModelView {
	if credentialID == "" {
		return views
	}
	var index map[string][]string
	if h.luaService != nil && h.luaService.ModelsPerCredential(typeKey) {
		index = h.luaService.ModelCredentials(providerID)
	}
	filtered := make([]modelinfo.ModelView, 0, len(views))
	for _, view := range views {
		if !view.Local {
			continue
		}
		if index != nil {
			if view.Custom || !slices.Contains(index[view.Name], credentialID) {
				continue
			}
		}
		filtered = append(filtered, view)
	}
	return filtered
}

func (h *Handler) attachModelStatuses(ctx context.Context, instance *models.ProviderInstance, credentialID, locale string, views []modelinfo.ModelView) []providerModelView {
	filtered := h.filterProviderModelViewsForCredential(instance.ID, instance.TypeKey, credentialID, views)
	statuses := h.resolveProviderModelStatuses(ctx, instance.ID, instance.TypeKey, credentialID, locale, filtered)
	result := make([]providerModelView, len(filtered))
	for index, view := range filtered {
		status := statuses[view.Name]
		if status.State == "" {
			status.State = modelStatusUnchecked
		}
		result[index] = providerModelView{ModelView: view, Status: status}
	}
	return result
}
