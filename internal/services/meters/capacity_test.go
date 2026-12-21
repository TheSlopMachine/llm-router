package meters

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

func TestCapacityTakesTheBestCredentialByItsLowestMeter(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := newTestService(t, &now)
	soon, late := now.Add(time.Minute), now.Add(time.Hour)
	observe := func(meter, credentialID, model string, remaining float64, resetsAt time.Time) {
		t.Helper()
		scope := luaplugin.MeterScope{ProviderID: "groq", Meter: meter, CredentialID: credentialID, Model: model}
		if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Limit: number(100), Remaining: number(remaining), ResetsAt: &resetsAt}); err != nil {
			t.Fatalf("observe: %v", err)
		}
	}
	capacity := func(credentialIDs ...string) map[string]Capacity {
		t.Helper()
		output, err := service.Capacity(ctx, "groq", credentialIDs, map[string]string{"llama": "", "other": ""})
		if err != nil {
			t.Fatalf("capacity: %v", err)
		}
		return output
	}
	if got := capacity("key-a"); len(got) != 0 {
		t.Fatalf("without readings = %+v", got)
	}

	observe("credits", "key-a", "", 80, late)
	observe("daily", "key-a", "llama", 20, soon)
	got := capacity("key-a")
	if got["llama"].Fraction != 0.2 || !got["llama"].ResetsAt.Equal(soon) || got["other"].Fraction != 0.8 {
		t.Fatalf("one key = %+v", got)
	}
	if got := capacity("key-a", "key-b"); len(got) != 0 {
		t.Fatalf("a key without readings is not limited: %+v", got)
	}

	observe("credits", "key-b", "", 50, late)
	if got := capacity("key-a", "key-b"); got["llama"].Fraction != 0.5 || got["other"].Fraction != 0.8 {
		t.Fatalf("two keys = %+v", got)
	}

	observe("daily", "key-a", "llama", 0, soon)
	if got := capacity("key-a", "key-b"); got["llama"].Exhausted || got["llama"].Fraction != 0.5 {
		t.Fatalf("one exhausted key = %+v", got)
	}
	observe("credits", "key-b", "", 0, late)
	if got := capacity("key-a", "key-b"); !got["llama"].Exhausted || !got["llama"].ResetsAt.Equal(soon) || got["other"].Exhausted {
		t.Fatalf("every key exhausted = %+v", got)
	}
	now = soon.Add(time.Second)
	if got := capacity("key-a", "key-b"); got["llama"].Exhausted || got["llama"].Fraction != 0.8 {
		t.Fatalf("after the reset = %+v", got)
	}
}

func TestCapacityIgnoresReportMetersAtZeroForRouting(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := newTestService(t, &now)
	scope := luaplugin.MeterScope{ProviderID: "bridge", Meter: "shown", CredentialID: "key-a"}
	if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Limit: number(100), Remaining: number(0)}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	got, err := service.Capacity(ctx, "bridge", []string{"key-a"}, map[string]string{"m": ""})
	if err != nil || got["m"].Exhausted || got["m"].Fraction != 0 {
		t.Fatalf("capacity = %+v, %v", got, err)
	}
}
