package maintenance

import (
	"slices"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func (s *stubModelInfo) disabledModels() []string {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]string(nil), s.disabled...)
}

// awaitProbes waits until the prober saw count probes.
func awaitProbes(t *testing.T, prober *stubProber, count int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(prober.probedModels()) < count {
		if time.Now().After(deadline) {
			t.Fatalf("probed = %v, want %d probes", prober.probedModels(), count)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitDisabled waits until the catalog disabled the given models.
func awaitDisabled(t *testing.T, catalog *stubModelInfo, want []string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Equal(catalog.disabledModels(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("disabled = %v, want %v", catalog.disabledModels(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSuspectModelDisablesUnavailableModel(t *testing.T) {
	service, catalog, prober := importStack(t, allAutomation(), nil)

	service.SuspectModel("groq", "broken", models.ProbeChat)
	awaitDisabled(t, catalog, []string{"broken"})

	service.SuspectModel("groq", "broken", models.ProbeChat)
	service.SuspectModel("groq", "busy", models.ProbeChat)
	awaitProbes(t, prober, 2)
	if probed := prober.probedModels(); !slices.Equal(probed, []string{"groq/broken@chat", "groq/busy@chat"}) {
		t.Fatalf("probed = %v, want one probe per model inside the cooldown", probed)
	}
	if disabled := catalog.disabledModels(); !slices.Equal(disabled, []string{"broken"}) {
		t.Fatalf("disabled = %v, want the quota-limited model kept", disabled)
	}
}

func TestPruneModelChecksDropsTimesPastCooldown(t *testing.T) {
	service, _, _ := importStack(t, allAutomation(), nil)
	now := time.Now()
	service.mutex.Lock()
	service.modelChecks["groq/old"] = now.Add(-modelCheckCooldown)
	service.modelChecks["groq/recent"] = now.Add(-time.Minute)
	service.mutex.Unlock()

	service.pruneModelChecks(now)

	service.mutex.Lock()
	defer service.mutex.Unlock()
	if _, kept := service.modelChecks["groq/old"]; kept {
		t.Fatal("check time past the cooldown is kept")
	}
	if _, kept := service.modelChecks["groq/recent"]; !kept {
		t.Fatal("check time inside the cooldown is dropped")
	}
}

func TestSuspectModelKeepsModelWhenDisableIsOff(t *testing.T) {
	config := allAutomation()
	config["disable_failed_models"] = false
	service, catalog, prober := importStack(t, config, nil)

	service.SuspectModel("groq", "broken", models.ProbeChat)
	service.SuspectModel("groq", "painter", models.ProbeImage)
	service.SuspectModel("groq", "director", models.ProbeVideo)

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if probed := prober.probedModels(); len(probed) != 0 {
			t.Fatalf("probed = %v, want none", probed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if disabled := catalog.disabledModels(); len(disabled) != 0 {
		t.Fatalf("disabled = %v, want none", disabled)
	}
}
