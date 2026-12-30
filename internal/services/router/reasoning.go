package router

import (
	"context"
	"math"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const (
	defaultBudgetCap  = 24576
	defaultMaxOutput  = 16384
	minThinkingBudget = 1024
)

var effortRanks = map[string]int{
	"none":    0,
	"minimal": 1,
	"low":     2,
	"medium":  3,
	"high":    4,
	"xhigh":   5,
	"max":     6,
}

// OpenRouter effort-to-budget ratios of max_output_tokens.
var effortRatios = map[string]float64{
	"none":    0,
	"minimal": 0.10,
	"low":     0.20,
	"medium":  0.50,
	"high":    0.80,
	"xhigh":   0.95,
	"max":     0.95,
}

// adaptRequestForModel clamps output token limits and adjusts reasoning
// controls to match the resolved model card. Returns a shallow copy when
// anything changes so virtual-model fallback keeps the caller's original
// request intact.
func (s *Service) adaptRequestForModel(ctx context.Context, providerID, modelName string, request *models.ChatCompletionRequest) *models.ChatCompletionRequest {
	if request == nil {
		return nil
	}
	info, found := s.peekModelInfo(ctx, providerID, modelName)
	if !found {
		return request
	}
	return adaptRequest(request, info)
}

func adaptRequest(request *models.ChatCompletionRequest, info models.ModelInfo) *models.ChatCompletionRequest {
	adapted := clampMaxOutputTokens(request, info)
	if adapted.ReasoningEffort == nil && adapted.Reasoning == nil {
		return adapted
	}
	return adaptReasoning(adapted, info)
}

func clampMaxOutputTokens(request *models.ChatCompletionRequest, info models.ModelInfo) *models.ChatCompletionRequest {
	if request == nil || info.MaxTokens <= 0 {
		return request
	}
	limit := int(info.MaxTokens)
	overMax := request.MaxTokens != nil && *request.MaxTokens > limit
	overCompletion := request.MaxCompletionTokens != nil && *request.MaxCompletionTokens > limit
	if !overMax && !overCompletion {
		return request
	}
	copied := *request
	if overMax {
		capped := limit
		copied.MaxTokens = &capped
	}
	if overCompletion {
		capped := limit
		copied.MaxCompletionTokens = &capped
	}
	return &copied
}

func adaptReasoning(request *models.ChatCompletionRequest, info models.ModelInfo) *models.ChatCompletionRequest {
	effort := ""
	if request.ReasoningEffort != nil {
		effort = strings.ToLower(strings.TrimSpace(*request.ReasoningEffort))
	} else if request.Reasoning != nil && request.Reasoning.Effort != "" {
		effort = strings.ToLower(strings.TrimSpace(request.Reasoning.Effort))
	}
	if effort == "default" {
		effort = ""
	}
	var budget *int
	if request.Reasoning != nil && request.Reasoning.MaxTokens != nil {
		value := *request.Reasoning.MaxTokens
		budget = &value
	}
	if effort == "" && budget == nil {
		return request
	}

	reasoning := info.Reasoning
	hasEfforts := reasoning != nil && len(reasoning.SupportedEfforts) > 0
	hasBudget := reasoning != nil && (reasoning.SupportsMaxTokens || reasoning.MaxBudgetTokens > 0)
	maxOutput := effectiveMaxOutput(request, info)

	copied := *request
	if request.Reasoning != nil {
		reasoningCopy := *request.Reasoning
		copied.Reasoning = &reasoningCopy
	}

	switch {
	case !hasEfforts && !hasBudget:
		copied.ReasoningEffort = nil
		if copied.Reasoning != nil {
			copied.Reasoning.Effort = ""
			copied.Reasoning.MaxTokens = nil
			if copied.Reasoning.Exclude == nil {
				copied.Reasoning = nil
			}
		}
		return &copied

	case hasEfforts && !hasBudget:
		if effort == "" && budget != nil {
			effort = effortForBudget(*budget, maxOutput)
		}
		if effort != "" {
			clamped := clampEffort(effort, reasoning.SupportedEfforts)
			copied.ReasoningEffort = &clamped
			if copied.Reasoning != nil {
				copied.Reasoning.Effort = clamped
			}
		}
		if copied.Reasoning != nil {
			copied.Reasoning.MaxTokens = nil
			if copied.Reasoning.Effort == "" && copied.Reasoning.Exclude == nil {
				copied.Reasoning = nil
			}
		}
		return &copied

	case !hasEfforts && hasBudget:
		if budget == nil && effort != "" {
			mapped := budgetForEffort(effort, reasoning.Mandatory, maxOutput, reasoning.MaxBudgetTokens)
			if copied.Reasoning == nil {
				copied.Reasoning = &models.ReasoningConfig{}
			}
			copied.Reasoning.MaxTokens = &mapped
		} else if budget != nil && reasoning.MaxBudgetTokens > 0 && int64(*budget) > reasoning.MaxBudgetTokens {
			capped := int(reasoning.MaxBudgetTokens)
			copied.Reasoning.MaxTokens = &capped
		}
		copied.ReasoningEffort = nil
		if copied.Reasoning != nil {
			copied.Reasoning.Effort = ""
		}
		return &copied

	default:
		if effort != "" {
			clamped := clampEffort(effort, reasoning.SupportedEfforts)
			copied.ReasoningEffort = &clamped
			if copied.Reasoning != nil {
				copied.Reasoning.Effort = clamped
			}
		}
		if budget != nil && reasoning.MaxBudgetTokens > 0 && int64(*budget) > reasoning.MaxBudgetTokens {
			capped := int(reasoning.MaxBudgetTokens)
			copied.Reasoning.MaxTokens = &capped
		}
		return &copied
	}
}

func effectiveMaxOutput(request *models.ChatCompletionRequest, info models.ModelInfo) int {
	if request.MaxCompletionTokens != nil && *request.MaxCompletionTokens > 0 {
		return *request.MaxCompletionTokens
	}
	if request.MaxTokens != nil && *request.MaxTokens > 0 {
		return *request.MaxTokens
	}
	if info.MaxTokens > 0 {
		return int(info.MaxTokens)
	}
	return defaultMaxOutput
}

func clampEffort(requested string, supported []string) string {
	for _, candidate := range supported {
		if strings.EqualFold(candidate, requested) {
			return candidate
		}
	}
	targetRank, known := effortRanks[requested]
	if !known {
		return supported[0]
	}
	best := supported[0]
	bestRank, bestKnown := effortRanks[strings.ToLower(best)]
	if !bestKnown {
		bestRank = 0
	}
	bestDiff := absInt(bestRank - targetRank)
	for _, candidate := range supported[1:] {
		rank, ok := effortRanks[strings.ToLower(candidate)]
		if !ok {
			continue
		}
		diff := absInt(rank - targetRank)
		if diff < bestDiff || (diff == bestDiff && preferEffort(rank, bestRank, targetRank)) {
			best, bestRank, bestDiff = candidate, rank, diff
		}
	}
	return best
}

func preferEffort(candidateRank, currentRank, targetRank int) bool {
	if targetRank > 0 && currentRank == 0 && candidateRank > 0 {
		return true
	}
	if targetRank > 0 && candidateRank == 0 && currentRank > 0 {
		return false
	}
	return candidateRank < currentRank
}

func budgetForEffort(effort string, mandatory bool, maxOutput int, maxBudgetTokens int64) int {
	ratio, ok := effortRatios[effort]
	if !ok {
		ratio = effortRatios["medium"]
	}
	if ratio == 0 {
		if mandatory {
			return minThinkingBudget
		}
		return 0
	}
	capTokens := defaultBudgetCap
	if maxBudgetTokens > 0 {
		capTokens = int(maxBudgetTokens)
	}
	budget := int(math.Round(float64(maxOutput) * ratio))
	if budget > capTokens {
		budget = capTokens
	}
	if budget < minThinkingBudget {
		budget = minThinkingBudget
	}
	if budget > capTokens {
		budget = capTokens
	}
	return budget
}

func effortForBudget(budget, maxOutput int) string {
	if budget <= 0 {
		return "none"
	}
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutput
	}
	ratio := float64(budget) / float64(maxOutput)
	switch {
	case ratio <= 0.15:
		return "minimal"
	case ratio <= 0.35:
		return "low"
	case ratio <= 0.65:
		return "medium"
	case ratio <= 0.88:
		return "high"
	default:
		return "max"
	}
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}
