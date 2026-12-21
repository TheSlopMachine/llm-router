package plugintest

import (
	"context"
	"sync"
	"time"
)

// frozenClock is the time of one case. It moves only when a plugin
// sleeps or the test calls t:advance, so waits cost no real time.
type frozenClock struct {
	mutex sync.Mutex
	start time.Time
	now   time.Time
}

func newFrozenClock() *frozenClock {
	start := time.Now().UTC().Truncate(time.Second)
	return &frozenClock{start: start, now: start}
}

func (clock *frozenClock) Now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.now
}

func (clock *frozenClock) Monotonic() time.Duration {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.now.Sub(clock.start)
}

// Sleep moves the clock at once.
func (clock *frozenClock) Sleep(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clock.advance(duration)
	return nil
}

func (clock *frozenClock) advance(duration time.Duration) {
	if duration <= 0 {
		return
	}
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.now = clock.now.Add(duration)
}

// clockSwitch is the clock of the test file's own state, which lives
// across cases: it reads the clock of the running case.
type clockSwitch struct {
	mutex   sync.Mutex
	current *frozenClock
}

func (clocks *clockSwitch) set(clock *frozenClock) {
	clocks.mutex.Lock()
	defer clocks.mutex.Unlock()
	clocks.current = clock
}

func (clocks *clockSwitch) clock() *frozenClock {
	clocks.mutex.Lock()
	defer clocks.mutex.Unlock()
	if clocks.current == nil {
		clocks.current = newFrozenClock()
	}
	return clocks.current
}

func (clocks *clockSwitch) Now() time.Time { return clocks.clock().Now() }

func (clocks *clockSwitch) Monotonic() time.Duration { return clocks.clock().Monotonic() }

func (clocks *clockSwitch) Sleep(ctx context.Context, duration time.Duration) error {
	return clocks.clock().Sleep(ctx, duration)
}
