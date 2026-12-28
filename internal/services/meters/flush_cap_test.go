package meters

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

func TestFlushCalendarFailureCapsConsumption(t *testing.T) {
	now := time.Date(2026, 6, 16, 15, 30, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	service.SetCalendar(func(context.Context) (calendar.Calendar, error) {
		return calendar.Calendar{}, errors.New("calendar down")
	})
	scope := luaplugin.MeterScope{ProviderID: "groq", Meter: "daily", CredentialID: "key-a", Model: "llama"}
	service.mutex.Lock()
	for i := 0; i < maxConsumptionMinutes+3; i++ {
		minute := now.Add(time.Duration(i) * time.Minute)
		service.addConsumption(scope, "llama", minute, consumedAmount{1, 1})
	}
	service.mutex.Unlock()
	if err := service.Flush(context.Background()); err == nil {
		t.Fatal("flush succeeded with a failing calendar")
	}
	minutes := map[time.Time]struct{}{}
	for key := range service.consumption {
		minutes[key.minute] = struct{}{}
	}
	if len(minutes) != maxConsumptionMinutes {
		t.Fatalf("minutes = %d, want %d", len(minutes), maxConsumptionMinutes)
	}
}
