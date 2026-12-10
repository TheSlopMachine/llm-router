package testutil

import (
	"strings"
	"testing"
	"time"
)

// TestSetupTestSQLite pins the shared SQLite fixture: empty database and
// cache files open with their full migrated schemas.
func TestSetupTestSQLite(t *testing.T) {
	t.Parallel()
	database := SetupTestSQLite(t)
	if database == nil || database.Handle == nil || database.Cache == nil || database.Events == nil {
		t.Fatalf("fixture returned no handle set")
	}
	for _, table := range []string{"router_tokens", "provider_instances", "plugin_storage"} {
		if !database.Handle.Migrator().HasTable(table) {
			t.Errorf("primary missing table %s", table)
		}
	}
	for _, table := range []string{"sessions", "metric_buckets", "plugin_storage"} {
		if !database.Cache.Migrator().HasTable(table) {
			t.Errorf("cache missing table %s", table)
		}
	}
}

// TestSetupTestSQLiteIsolatesFixtures proves a write in one fixture never
// reaches another, since fixtures copy one shared template.
func TestSetupTestSQLiteIsolatesFixtures(t *testing.T) {
	t.Parallel()
	first := SetupTestSQLite(t)
	second := SetupTestSQLite(t)
	if err := first.Handle.Exec("CREATE TABLE isolation_probe (id INTEGER)").Error; err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	if second.Handle.Migrator().HasTable("isolation_probe") {
		t.Fatalf("second fixture sees a table created in the first")
	}
}

func TestParseSSEFramesAndEventNames(t *testing.T) {
	t.Parallel()
	body := ": keepalive\nevent: message_start\ndata: {\"a\":1}\n\nevent: ping\ndata: x\ndata: y\n\n"
	events, err := ParseSSE(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("frames: got %d, want 2 (%+v)", len(events), events)
	}
	if events[0].Name != "message_start" || events[0].Data != `{"a":1}` {
		t.Errorf("first frame: %+v", events[0])
	}
	if events[1].Name != "ping" || events[1].Data != "x\ny" {
		t.Errorf("multi-line data frame: %+v", events[1])
	}
}

func TestParseSSERejectsNonSSEBody(t *testing.T) {
	t.Parallel()
	if _, err := ParseSSE(strings.NewReader("{\"error\":\"json body\"}\n")); err == nil {
		t.Fatal("a JSON body must not parse as SSE")
	}
}

func TestParseChatStreamRequiresDoneTerminator(t *testing.T) {
	t.Parallel()
	complete := "data: {\"id\":\"c1\",\"choices\":[]}\n\ndata: [DONE]\n\n"
	chunks, err := ParseChatStream(strings.NewReader(complete))
	if err != nil {
		t.Fatalf("complete stream: %v", err)
	}
	if len(chunks) != 1 || chunks[0].ID != "c1" {
		t.Fatalf("chunks: %+v", chunks)
	}
	if _, err := ParseChatStream(strings.NewReader("data: {\"id\":\"c1\"}\n\n")); err == nil {
		t.Fatal("stream without [DONE] must fail")
	}
	if _, err := ParseChatStream(strings.NewReader("data: [DONE]\n\ndata: {\"id\":\"late\"}\n\n")); err == nil {
		t.Fatal("frame after [DONE] must fail")
	}
}

func TestEventuallyReturnsOnceConditionHolds(t *testing.T) {
	t.Parallel()
	started := time.Now()
	Eventually(t, time.Second, func() bool { return time.Since(started) > 20*time.Millisecond }, "twenty milliseconds pass")
}
