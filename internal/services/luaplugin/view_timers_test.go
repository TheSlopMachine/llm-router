package luaplugin

import (
	"testing"
	"time"
)

func intervalNode(key string, every int64, handle string, immediate bool) map[string]any {
	return map[string]any{"type": "interval", "key": key, "every_ms": every, "on_tick": handle, "immediate": immediate}
}

func TestViewScheduleKeepsTimersAcrossRenders(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	schedule := ViewSchedule{}
	schedule.Sync([]any{intervalNode("poll", 5000, "h1", false)}, start)
	schedule.Sync([]any{intervalNode("poll", 5000, "h2", false)}, start.Add(3*time.Second))
	id, due, ok := schedule.Next()
	if !ok || !due.Equal(start.Add(5*time.Second)) {
		t.Fatalf("the schedule moved: %v %v", due, ok)
	}
	if handle := schedule.Fire(id); handle != "h2" {
		t.Fatalf("handle %q, want the latest one", handle)
	}
	if _, due, _ = schedule.Next(); !due.Equal(start.Add(10 * time.Second)) {
		t.Fatalf("second tick at %v", due)
	}
	schedule.skipMissed(id, start.Add(21*time.Second))
	if _, due, _ = schedule.Next(); !due.Equal(start.Add(25 * time.Second)) {
		t.Fatalf("missed ticks were kept: %v", due)
	}

	schedule.Sync([]any{intervalNode("poll", 7000, "h3", false)}, start.Add(30*time.Second))
	if _, due, _ = schedule.Next(); !due.Equal(start.Add(37 * time.Second)) {
		t.Fatalf("new settings must restart the timer: %v", due)
	}
	schedule.Sync(nil, start)
	if _, _, ok = schedule.Next(); ok {
		t.Fatal("a removed node must stop its timer")
	}
}

func TestViewScheduleTimeoutsAndHiddenNodes(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	tree := []any{map[string]any{"type": "vstack", "children": []any{
		map[string]any{"type": "timeout", "after_ms": int64(2000), "on_fire": "after"},
		map[string]any{"type": "timeout", "at": float64(start.Unix() + 1), "on_fire": "at"},
		intervalNode("now", 60000, "tick", true),
		map[string]any{"type": "vstack", "visible": false, "children": []any{intervalNode("hidden", 1000, "hidden", true)}},
	}}}
	schedule := ViewSchedule{}
	schedule.Sync(tree, start)
	var fired []string
	for {
		id, due, ok := schedule.Next()
		if !ok || due.After(start.Add(10*time.Second)) {
			break
		}
		fired = append(fired, schedule.Fire(id))
		schedule.Sync(tree, due)
	}
	if len(fired) != 3 || fired[0] != "tick" || fired[1] != "at" || fired[2] != "after" {
		t.Fatalf("fired %v, want tick, at, after once each", fired)
	}
}
