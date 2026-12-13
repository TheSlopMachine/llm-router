package maintenance

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
)

func TestImportModelsSchedulesOnlyNonTerminalFailures(t *testing.T) {
	views := []modelinfo.ModelView{
		modelView("healthy", models.ProbeChat),
		modelView("broken", models.ProbeChat),
		modelView("inconclusive", models.ProbeChat),
		modelView("ratelimited", models.ProbeChat),
		modelView("upstream", models.ProbeChat),
		modelView("unsupported", models.ProbeChat),
	}
	service, catalog, prober := importStack(t, allAutomation(), views)
	prober.verdicts = map[string]router.TestResult{
		"groq/healthy":      {OK: true},
		"groq/broken":       {Code: "model_unavailable"},
		"groq/inconclusive": {Code: "unknown", Summary: "health check inconclusive"},
		"groq/ratelimited":  {Code: "quota_exceeded", QuotaExceeded: true},
		"groq/upstream":     {Code: "upstream_error"},
		"groq/unsupported":  {Code: "unsupported"},
	}

	if _, err := service.ImportModels(context.Background(), "groq"); err != nil {
		t.Fatalf("import: %v", err)
	}

	// Not due immediately, due in 24h.
	if dueNow, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(23*time.Hour), 20); len(dueNow) != 0 {
		t.Fatalf("rechecks due too early: %+v", dueNow)
	}
	dueTomorrow, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(25*time.Hour), 20)
	var names []string
	for _, item := range dueTomorrow {
		names = append(names, item.ModelName)
	}
	slices.Sort(names)
	want := []string{"inconclusive", "ratelimited", "upstream"}
	if !slices.Equal(names, want) {
		t.Fatalf("scheduled = %v, want %v", names, want)
	}
}

func TestObserveModelCheckManualAndSuspectDeduplication(t *testing.T) {
	service, catalog, prober := importStack(t, allAutomation(), nil)
	prober.verdicts = map[string]router.TestResult{
		"groq/busy": {Code: "unknown", Summary: "health check inconclusive"},
	}

	// Manual test schedules once; repeated calls keep a single row.
	service.ObserveModelCheck(context.Background(), "groq/busy", "", router.TestResult{Code: "unknown"})
	service.ObserveModelCheck(context.Background(), "groq/busy", "chat", router.TestResult{Code: "quota_exceeded", QuotaExceeded: true})
	// Priced endpoints and disabled models are never scheduled.
	service.ObserveModelCheck(context.Background(), "groq/painter", models.ProbeImage, router.TestResult{Code: "unknown"})
	_ = catalog.DisableModel(context.Background(), "groq", "off")
	service.ObserveModelCheck(context.Background(), "groq/off", models.ProbeChat, router.TestResult{Code: "unknown"})

	due, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(25*time.Hour), 20)
	if len(due) != 1 || due[0].ModelName != "busy" {
		t.Fatalf("due = %+v, want only groq/busy", due)
	}

	// SuspectModel clearing on healthy removes the scheduled recheck.
	prober.verdicts["groq/busy"] = router.TestResult{OK: true}
	service.SuspectModel("groq", "busy", models.ProbeChat)
	awaitProbes(t, prober, 1)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if remaining, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(25*time.Hour), 20); len(remaining) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("SuspectModel healthy verdict did not clear scheduled recheck")
}

func TestRunDueModelRechecksOutcomesAndNoCap(t *testing.T) {
	service, catalog, prober := importStack(t, allAutomation(), nil)
	virtualSyncer := &stubVirtualSyncer{}
	service.SetVirtualSyncer(virtualSyncer)

	past := nowUTC().Add(-time.Minute)
	_ = catalog.ScheduleModelRecheck(context.Background(), "groq", "recovered", models.ProbeChat, "unknown", past)
	_ = catalog.ScheduleModelRecheck(context.Background(), "groq", "dead", models.ProbeChat, "quota_exceeded", past)
	_ = catalog.ScheduleModelRecheck(context.Background(), "groq", "still-busy", models.ProbeChat, "unknown", past)

	prober.verdicts = map[string]router.TestResult{
		"groq/recovered":  {OK: true},
		"groq/dead":       {Code: "model_unavailable"},
		"groq/still-busy": {Code: "unknown", Summary: "health check inconclusive"},
	}

	service.runDueModelRechecks(context.Background())

	if !slices.Equal(catalog.disabledModels(), []string{"dead"}) {
		t.Fatalf("disabled = %v, want [dead]", catalog.disabledModels())
	}
	if !slices.Equal(virtualSyncer.calls, []string{"groq"}) {
		t.Fatalf("virtual sync calls = %v, want [groq]", virtualSyncer.calls)
	}
	if dueNow, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(23*time.Hour), 20); len(dueNow) != 0 {
		t.Fatalf("expected no immediately due rechecks, got %+v", dueNow)
	}
	dueNextDay, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(25*time.Hour), 20)
	if len(dueNextDay) != 1 || dueNextDay[0].ModelName != "still-busy" {
		t.Fatalf("dueNextDay = %+v, want only still-busy rescheduled", dueNextDay)
	}

	// Repeated non-terminal failures continue rescheduling without a cap.
	for day := 0; day < 10; day++ {
		_ = catalog.ScheduleModelRecheck(context.Background(), "groq", "still-busy", models.ProbeChat, "unknown", nowUTC().Add(-time.Minute))
		service.runDueModelRechecks(context.Background())
		rescheduled, _ := catalog.DueModelRechecks(context.Background(), nowUTC().Add(25*time.Hour), 20)
		if len(rescheduled) != 1 || rescheduled[0].ModelName != "still-busy" {
			t.Fatalf("iteration %d: still-busy dropped instead of rescheduling: %+v", day, rescheduled)
		}
	}
}
