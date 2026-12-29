package dockerhost

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"testing"
	"time"
)

func logFrame(stream byte, payload string) []byte {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
	return append(header, payload...)
}

func TestLogEntriesInterleavesAndParsesTimestamps(t *testing.T) {
	service, current, daemon := newFakeSession(t)
	policy := Policy{PluginID: "tester/plugin"}
	daemon.containers["c-1"] = &fakeContainer{
		id:      "c-1",
		name:    current.containerName(policy.PluginID, target{key: "app"}),
		running: true,
		labels: map[string]string{
			labelNamespace: current.namespace,
			labelPlugin:    policy.PluginID,
			labelKey:       "app",
			labelService:   "",
		},
	}
	var seenQuery string
	daemon.logs = func(r *http.Request) []byte {
		seenQuery = r.URL.RawQuery
		var buffer bytes.Buffer
		buffer.Write(logFrame(1, "2026-12-29T23:00:01.000000000Z stdout first\n"))
		buffer.Write(logFrame(1, "2026-12-29T23:00:03.000000000Z stdout third\n"))
		buffer.Write(logFrame(2, "2026-12-29T23:00:02.000000000Z stderr second\n"))
		buffer.Write(logFrame(2, "continuation line\n"))
		return buffer.Bytes()
	}

	result, err := service.LogEntries(context.Background(), policy, "app", LogQuery{Tail: 100})
	if err != nil {
		t.Fatalf("LogEntries error: %v", err)
	}
	if result.Truncated {
		t.Fatal("expected Truncated = false")
	}
	if len(result.Entries) != 4 {
		t.Fatalf("entries = %#v, want 4", result.Entries)
	}
	want := []LogEntry{
		{Timestamp: "2026-12-29T23:00:01.000000000Z", Text: "stdout first"},
		{Timestamp: "2026-12-29T23:00:02.000000000Z", Text: "stderr second"},
		{Timestamp: "", Text: "continuation line"},
		{Timestamp: "2026-12-29T23:00:03.000000000Z", Text: "stdout third"},
	}
	for i := range want {
		if result.Entries[i] != want[i] {
			t.Fatalf("entry[%d] = %#v, want %#v", i, result.Entries[i], want[i])
		}
	}
	if seenQuery == "" {
		t.Fatal("expected logs query")
	}

	daemon.logs = func(r *http.Request) []byte {
		seenQuery = r.URL.RawQuery
		return nil
	}
	empty, err := service.LogEntries(context.Background(), policy, "app", LogQuery{
		Tail:  50,
		Since: time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("empty LogEntries error: %v", err)
	}
	if empty.Entries == nil || len(empty.Entries) != 0 {
		t.Fatalf("empty entries = %#v, want non-nil empty slice", empty.Entries)
	}
}
