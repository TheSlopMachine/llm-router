package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// viewTimerNode is one interval or timeout node of a render.
type viewTimerNode struct {
	id       string
	settings string
	handle   string
	every    time.Duration
	due      func(now time.Time) time.Time
}

// scheduledTimer is a timer node with the time it fires next.
type scheduledTimer struct {
	viewTimerNode
	next time.Time
	// done marks a timeout that fired.
	done bool
}

// ViewSchedule holds the timers of one view. A timer keeps its schedule
// across renders while its key and settings stay the same. The dashboard
// sessions and the plugin test runner share it.
type ViewSchedule struct {
	timers map[string]*scheduledTimer
}

// Sync takes the timers of a new render.
func (schedule *ViewSchedule) Sync(tree []any, now time.Time) {
	current := map[string]*scheduledTimer{}
	for _, node := range viewTimerNodes(tree, "", nil) {
		if existing := schedule.timers[node.id]; existing != nil && existing.settings == node.settings {
			existing.handle = node.handle
			current[node.id] = existing
			continue
		}
		current[node.id] = &scheduledTimer{viewTimerNode: node, next: node.due(now)}
	}
	schedule.timers = current
}

// Next returns the timer that comes due first.
func (schedule *ViewSchedule) Next() (id string, due time.Time, ok bool) {
	for candidate, timer := range schedule.timers {
		if timer.done {
			continue
		}
		if !ok || timer.next.Before(due) || (timer.next.Equal(due) && candidate < id) {
			id, due, ok = candidate, timer.next, true
		}
	}
	return id, due, ok
}

// Fire returns the action handle of a timer and moves its schedule on.
func (schedule *ViewSchedule) Fire(id string) string {
	timer := schedule.timers[id]
	if timer.every > 0 {
		timer.next = timer.next.Add(timer.every)
	} else {
		timer.done = true
	}
	return timer.handle
}

// skipMissed drops the ticks of an interval that came due before now.
func (schedule *ViewSchedule) skipMissed(id string, now time.Time) {
	timer := schedule.timers[id]
	if timer == nil || timer.every <= 0 || timer.next.After(now) {
		return
	}
	missed := now.Sub(timer.next)/timer.every + 1
	timer.next = timer.next.Add(missed * timer.every)
}

// viewTimerNodes collects the timers of the visible nodes. A node is
// identified by its path: its key, or its type and position.
func viewTimerNodes(nodes []any, path string, found []viewTimerNode) []viewTimerNode {
	for index, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok || node["visible"] == false {
			continue
		}
		kind, _ := node["type"].(string)
		id := fmt.Sprintf("%s/%s%d", path, kind, index)
		if key, ok := node["key"].(string); ok && key != "" {
			id = path + "/" + key
		}
		switch kind {
		case "interval":
			handle, _ := node["on_tick"].(string)
			milliseconds, _ := node["every_ms"].(int64)
			if handle == "" || milliseconds <= 0 {
				break
			}
			every := time.Duration(milliseconds) * time.Millisecond
			immediate := node["immediate"] == true
			found = append(found, viewTimerNode{
				id: id, settings: fmt.Sprintf("interval:%d", milliseconds), handle: handle, every: every,
				due: func(now time.Time) time.Time {
					if immediate {
						return now
					}
					return now.Add(every)
				},
			})
		case "timeout":
			handle, _ := node["on_fire"].(string)
			if handle == "" {
				break
			}
			timer := viewTimerNode{id: id, handle: handle, settings: "timeout", due: func(now time.Time) time.Time { return now }}
			if after, ok := node["after_ms"].(int64); ok {
				timer.settings = fmt.Sprintf("timeout:after:%d", after)
				timer.due = func(now time.Time) time.Time { return now.Add(time.Duration(after) * time.Millisecond) }
			} else if at, ok := node["at"].(float64); ok {
				seconds, fraction := math.Modf(at)
				due := time.Unix(int64(seconds), int64(fraction*float64(time.Second)))
				timer.settings = fmt.Sprintf("timeout:at:%v", at)
				timer.due = func(time.Time) time.Time { return due }
			}
			found = append(found, timer)
		}
		if children, ok := node["children"].([]any); ok {
			found = viewTimerNodes(children, id, found)
		}
		if actions, ok := node["actions"].([]any); ok {
			found = viewTimerNodes(actions, id+":actions", found)
		}
	}
	return found
}

// armViewTimer waits for the next timer of a session. Timers run while a
// browser follows the stream; an overdue one fires when it comes back.
func (s *Service) armViewTimer(session *viewSession) {
	session.mutex.Lock()
	defer session.mutex.Unlock()
	if session.wake != nil {
		session.wake.Stop()
		session.wake = nil
	}
	if session.closed || session.ticking || len(session.listeners) == 0 {
		return
	}
	_, due, ok := session.schedule.Next()
	if !ok {
		return
	}
	session.wake = time.AfterFunc(time.Until(due), func() { s.runDueViewTimers(session) })
}

// runDueViewTimers fires the due timers of a session one after another, so
// timers with the same period do not push each other out.
func (s *Service) runDueViewTimers(session *viewSession) {
	// Add before the cancel check: stopBackground can Wait between Err and
	// Add, and then miss this goroutine.
	s.background.Add(1)
	defer s.background.Done()
	background := s.backgroundContext()
	if background.Err() != nil {
		return
	}
	session.mutex.Lock()
	if session.ticking {
		session.mutex.Unlock()
		return
	}
	session.ticking = true
	session.mutex.Unlock()
	for background.Err() == nil {
		session.mutex.Lock()
		id, due, ok := session.schedule.Next()
		if !ok || session.closed || len(session.listeners) == 0 || due.After(time.Now()) {
			session.mutex.Unlock()
			break
		}
		handle := session.schedule.Fire(id)
		action, _ := session.lookup(handle)
		session.mutex.Unlock()

		ctx, cancel := context.WithTimeout(background, session.actionTimeout(action.name))
		_, err := s.ViewEvent(ctx, session.login, session.id, 0, handle, nil, nil, "")
		cancel()
		if err != nil && !errors.Is(err, ErrViewBusy) && !errors.Is(err, ErrViewStale) && !errors.Is(err, ErrViewSessionMissing) {
			s.getLogger().Warn("View timer action fails", "plugin", session.pluginID, "error", err.Error())
		}

		session.mutex.Lock()
		session.schedule.skipMissed(id, time.Now())
		session.mutex.Unlock()
	}
	session.mutex.Lock()
	session.ticking = false
	session.mutex.Unlock()
	s.armViewTimer(session)
}
