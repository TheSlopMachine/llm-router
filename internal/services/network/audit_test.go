package network

import (
	"testing"
	"time"
)

func TestRecentDialersLockedPrunesExpiredEntries(t *testing.T) {
	rt := &runtime{
		inboundDialers: map[string]time.Time{
			"expired": time.Now().Add(-dialerMemory - time.Minute),
			"fresh":   time.Now(),
		},
	}
	rt.mutex.Lock()
	count := rt.recentDialersLocked()
	remaining := len(rt.inboundDialers)
	rt.mutex.Unlock()
	if count != 1 {
		t.Fatalf("expected 1 fresh dialer, got %d", count)
	}
	if remaining != 1 {
		t.Fatalf("expected expired dialer pruned from map, got %d entries", remaining)
	}
}
