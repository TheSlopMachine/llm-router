package meters

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// The first change goes out at once and a burst after it goes out as one,
// so the last state is never missed.
func TestChangesJoinABurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		published := map[changedTopic]int{}
		calls := make(chan changedTopic, 100)
		service := &Service{}
		service.SetPublisher(func(_ context.Context, providerID, topic string) { calls <- changedTopic{providerID, topic} })
		drain := func() {
			synctest.Wait()
			for len(calls) > 0 {
				published[<-calls]++
			}
		}
		meterTopic := changedTopic{"groq", luaplugin.TopicMeters}
		for range 10 {
			service.meterChanged("groq")
		}
		service.changes.note("groq", luaplugin.TopicCredentials)
		service.meterChanged("other")
		drain()
		if published[meterTopic] != 1 || published[changedTopic{"groq", luaplugin.TopicCredentials}] != 1 || published[changedTopic{"other", luaplugin.TopicMeters}] != 1 {
			t.Fatalf("at once: %v", published)
		}
		time.Sleep(publishInterval + time.Millisecond)
		drain()
		if published[meterTopic] != 2 {
			t.Fatalf("after the interval: %v, want the burst once more", published)
		}
		time.Sleep(10 * publishInterval)
		drain()
		if published[meterTopic] != 2 || published[changedTopic{"other", luaplugin.TopicMeters}] != 1 {
			t.Fatalf("without changes: %v", published)
		}
	})
}

// Observations publish only when they change the reading.
func TestSameReadingIsNoChange(t *testing.T) {
	now := time.Now()
	service := consumeService(t, &now, false)
	calls := make(chan string, 10)
	service.SetPublisher(func(_ context.Context, _, topic string) { calls <- topic })
	limit, left := 100.0, 40.0
	observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: &limit, Remaining: &left})
	if topic := <-calls; topic != luaplugin.TopicMeters {
		t.Fatalf("topic %q", topic)
	}
	observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: &limit, Remaining: &left})
	service.changes.mutex.Lock()
	again := service.changes.waiting[changedTopic{"groq", luaplugin.TopicMeters}]
	service.changes.mutex.Unlock()
	if again {
		t.Fatal("an equal reading counts as a change")
	}
}
