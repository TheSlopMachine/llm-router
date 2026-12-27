package router

import (
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func stringPtr(value string) *string { return &value }
func intPtr(value int) *int          { return &value }

func TestAdaptReasoning_ClampsUnsupportedEffort(t *testing.T) {
	original := &models.ChatCompletionRequest{
		Model:           "google/gemini-3.6-flash",
		ReasoningEffort: stringPtr("xhigh"),
	}
	info := models.ModelInfo{
		Name: "gemini-3.6-flash",
		Reasoning: &models.ModelReasoning{
			SupportedEfforts: []string{"high", "medium", "low", "none"},
		},
	}
	adapted := adaptReasoning(original, info)
	if adapted.ReasoningEffort == nil || *adapted.ReasoningEffort != "high" {
		t.Fatalf("clamped effort = %v, want high", adapted.ReasoningEffort)
	}
	if *original.ReasoningEffort != "xhigh" {
		t.Fatalf("original request mutated: %q", *original.ReasoningEffort)
	}

	zaiInfo := models.ModelInfo{
		Name: "glm-4.5-flash",
		Reasoning: &models.ModelReasoning{
			SupportedEfforts: []string{"max", "none"},
		},
	}
	adaptedZai := adaptReasoning(original, zaiInfo)
	if adaptedZai.ReasoningEffort == nil || *adaptedZai.ReasoningEffort != "max" {
		t.Fatalf("zai effort = %v, want max", adaptedZai.ReasoningEffort)
	}
}

func TestAdaptReasoning_EffortToBudgetUsesOpenRouterRatiosAndModelCap(t *testing.T) {
	flashInfo := models.ModelInfo{
		Name:      "gemini-2.5-flash",
		MaxTokens: 65536,
		Reasoning: &models.ModelReasoning{
			SupportsMaxTokens: true,
			MaxBudgetTokens:   24576,
		},
	}
	// Request with explicit max_tokens=8000 -> medium (50%) = 4000.
	original := &models.ChatCompletionRequest{
		Model:           "google/gemini-2.5-flash",
		MaxTokens:       intPtr(8000),
		ReasoningEffort: stringPtr("medium"),
	}
	adapted := adaptReasoning(original, flashInfo)
	if adapted.ReasoningEffort != nil {
		t.Fatalf("reasoning_effort should be cleared, got %q", *adapted.ReasoningEffort)
	}
	if adapted.Reasoning == nil || adapted.Reasoning.MaxTokens == nil || *adapted.Reasoning.MaxTokens != 4000 {
		t.Fatalf("reasoning.max_tokens = %+v, want 4000", adapted.Reasoning)
	}
	if *original.ReasoningEffort != "medium" {
		t.Fatalf("original request mutated: %q", *original.ReasoningEffort)
	}

	// Without request max_tokens, falls back to info.MaxTokens (65536), capped at MaxBudgetTokens (24576).
	highReq := &models.ChatCompletionRequest{
		Model:           "google/gemini-2.5-flash",
		ReasoningEffort: stringPtr("high"),
	}
	adaptedHigh := adaptReasoning(highReq, flashInfo)
	if adaptedHigh.Reasoning == nil || adaptedHigh.Reasoning.MaxTokens == nil || *adaptedHigh.Reasoning.MaxTokens != 24576 {
		t.Fatalf("high capped budget = %+v, want 24576", adaptedHigh.Reasoning)
	}

	// Gemini 2.5 Pro with MaxBudgetTokens=32768 caps at 32768.
	proInfo := models.ModelInfo{
		Name:      "gemini-2.5-pro",
		MaxTokens: 65536,
		Reasoning: &models.ModelReasoning{
			SupportsMaxTokens: true,
			MaxBudgetTokens:   32768,
		},
	}
	adaptedPro := adaptReasoning(highReq, proInfo)
	if adaptedPro.Reasoning == nil || adaptedPro.Reasoning.MaxTokens == nil || *adaptedPro.Reasoning.MaxTokens != 32768 {
		t.Fatalf("pro capped budget = %+v, want 32768", adaptedPro.Reasoning)
	}
}

func TestAdaptReasoning_BudgetToEffortForEffortOnlyModel(t *testing.T) {
	original := &models.ChatCompletionRequest{
		Model:     "google/gemini-3.6-flash",
		MaxTokens: intPtr(10000),
		Reasoning: &models.ReasoningConfig{MaxTokens: intPtr(8000)},
	}
	info := models.ModelInfo{
		Name: "gemini-3.6-flash",
		Reasoning: &models.ModelReasoning{
			SupportedEfforts: []string{"high", "medium", "low", "none"},
		},
	}
	adapted := adaptReasoning(original, info)
	if adapted.ReasoningEffort == nil || *adapted.ReasoningEffort != "high" {
		t.Fatalf("reasoning_effort = %v, want high", adapted.ReasoningEffort)
	}
	if adapted.Reasoning != nil && adapted.Reasoning.MaxTokens != nil {
		t.Fatalf("reasoning.max_tokens should be cleared, got %d", *adapted.Reasoning.MaxTokens)
	}
}

func TestAdaptReasoning_StripsForNonReasoningModel(t *testing.T) {
	original := &models.ChatCompletionRequest{
		Model:           "groq/llama",
		ReasoningEffort: stringPtr("xhigh"),
		Reasoning:       &models.ReasoningConfig{Effort: "xhigh", MaxTokens: intPtr(2048)},
	}
	adapted := adaptReasoning(original, models.ModelInfo{Name: "llama"})
	if adapted.ReasoningEffort != nil || adapted.Reasoning != nil {
		t.Fatalf("expected reasoning cleared, got effort=%v reasoning=%+v", adapted.ReasoningEffort, adapted.Reasoning)
	}
}
