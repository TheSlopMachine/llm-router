package metrics

import (
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestStartStopNoTickerRace(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	for i := 0; i < 20; i++ {
		service := New(database, slog.Default())
		service.Start()
		service.Stop()
	}
}

func TestFetchBucketsConcurrentRecordEvent(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service := New(database, slog.Default())
	now := time.Now().UTC().Truncate(time.Minute)

	service.recordEvent(models.MetricEvent{
		Timestamp:    now,
		ProviderID:   "demo",
		ProviderType: "mock",
		Model:        "demo/model-a",
		TokenID:      "tok-1",
		TokensInput:  10,
		Duration:     time.Millisecond,
	})

	stop := make(chan struct{})
	var waitGroup sync.WaitGroup
	waitGroup.Add(2)

	go func() {
		defer waitGroup.Done()
		for i := 0; i < 500; i++ {
			service.recordEvent(models.MetricEvent{
				Timestamp:    now,
				ProviderID:   "demo",
				ProviderType: "mock",
				Model:        models.ModelId("demo/model-" + string(rune('a'+(i%5)))),
				TokenID:      "tok-1",
				TokensInput:  1,
				TokensOutput: 2,
				Duration:     time.Millisecond,
				ErrorType:    "rate_limit",
			})
		}
		close(stop)
	}()

	go func() {
		defer waitGroup.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if _, err := service.QueryUsage(models.MetricsFilters{Period: calendar.Hour}); err != nil {
					t.Errorf("QueryUsage failed: %v", err)
					return
				}
				if err := service.flush(); err != nil {
					t.Errorf("flush failed: %v", err)
					return
				}
				if _, err := service.QueryLastActivity(models.MetricsFilters{ProviderID: "demo", Model: "demo/model-a"}); err != nil {
					t.Errorf("QueryLastActivity failed: %v", err)
					return
				}
				if _, err := service.GetTokenUsage(); err != nil {
					t.Errorf("GetTokenUsage failed: %v", err)
					return
				}
			}
		}
	}()

	waitGroup.Wait()

	// No request is lost or counted twice between flushes.
	usage, err := service.GetTokenUsage()
	if err != nil {
		t.Fatalf("GetTokenUsage failed: %v", err)
	}
	if usage["tok-1"] == nil || usage["tok-1"].Requests != 501 {
		t.Fatalf("token usage: %+v, want 501 requests", usage["tok-1"])
	}
}
