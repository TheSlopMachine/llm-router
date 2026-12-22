package meters

import (
	"context"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// publishInterval bounds how often one topic of one provider is published.
// A busy provider changes its meters with every request.
const publishInterval = time.Second

type changedTopic struct {
	providerID string
	topic      string
}

// changes tells open plugin views what changed. The first change goes out
// at once; later ones within the interval go out together at its end.
type changes struct {
	mutex   sync.Mutex
	publish func(ctx context.Context, providerID, topic string)
	// waiting holds the topics published within the interval. The value
	// reports another change since.
	waiting map[changedTopic]bool
}

// SetPublisher wires the events of open plugin views (called once at
// startup).
func (s *Service) SetPublisher(publish func(ctx context.Context, providerID, topic string)) {
	s.changes.mutex.Lock()
	defer s.changes.mutex.Unlock()
	s.changes.publish = publish
}

// note reports a change. It never blocks, so callers may hold the mutex of
// the service.
func (c *changes) note(providerID, topic string) {
	key := changedTopic{providerID: providerID, topic: topic}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.publish == nil {
		return
	}
	if _, waits := c.waiting[key]; waits {
		c.waiting[key] = true
		return
	}
	if c.waiting == nil {
		c.waiting = map[changedTopic]bool{}
	}
	c.waiting[key] = false
	go c.publish(context.Background(), providerID, topic)
	time.AfterFunc(publishInterval, func() { c.settle(key) })
}

// settle ends the interval of a topic and starts the next one when the
// topic changed meanwhile.
func (c *changes) settle(key changedTopic) {
	c.mutex.Lock()
	again := c.waiting[key]
	delete(c.waiting, key)
	c.mutex.Unlock()
	if again {
		c.note(key.providerID, key.topic)
	}
}

func (s *Service) meterChanged(providerID string) {
	s.changes.note(providerID, luaplugin.TopicMeters)
}

// sameReading reports whether two states of a scope say the same.
func sameReading(first, second record.MeterState) bool {
	return equalNumber(first.Used, second.Used) && equalNumber(first.Limit, second.Limit) &&
		equalNumber(first.Remaining, second.Remaining) && equalNumber(first.Fraction, second.Fraction) &&
		first.Consumed == second.Consumed &&
		equalTime(first.ResetsAt, second.ResetsAt) && equalTime(first.ExhaustedUntil, second.ExhaustedUntil)
}

func equalNumber(first, second *float64) bool {
	if first == nil || second == nil {
		return first == second
	}
	return *first == *second
}

func equalTime(first, second *time.Time) bool {
	if first == nil || second == nil {
		return first == second
	}
	return first.Equal(*second)
}
