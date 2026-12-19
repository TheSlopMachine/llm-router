package events

import (
	"context"
	"testing"
	"time"
)

func TestQueryCapsLimit(t *testing.T) {
	service := openEvents(t)
	ctx := context.Background()
	now := time.Now().UTC()
	total := MaxLimit + 10
	for i := 0; i < total; i++ {
		if err := service.Append(ctx, now, SeverityInfo, "event", nil); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	entries, err := service.Query(ctx, Query{Limit: total + 5000})
	if err != nil {
		t.Fatalf("query with huge limit: %v", err)
	}
	if len(entries) != MaxLimit {
		t.Fatalf("got %d entries, want capped at %d", len(entries), MaxLimit)
	}
}
