package provider

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/logging"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const disableHookPluginSource = `local plugin = require("plugin")
local errors = require("errors")

plugin.manifest { id = "tester/disable-hooks", name = "Disable Hook Plugin", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("disable-hooks-type", {
  chat = function(ctx, request, reply)
    error(errors.unavailable("unreachable"))
  end,
  lifecycle = {
    stop = function(ctx)
      local entry = { reason = ctx.event.reason }
      if ctx.provider ~= nil then entry.provider = ctx.provider.id end
      ctx.storage("hooks"):set("deinit", entry)
      print("deinit:" .. ctx.event.reason)
    end,
  },
})
`

// hookDeinitLogLength waits for the disable hook's log line, then returns the
// log length. The hook writes storage before its print line lands, so
// snapshotting right after the storage poll races a late first line and
// misreads it as a refire on the repeat disable below.
func hookDeinitLogLength(t *testing.T, luaService *luaplugin.Service, pluginID string) int {
	t.Helper()
	length := 0
	testutil.Eventually(t, 10*time.Second, func() bool {
		entries, err := luaService.Logs(context.Background(), pluginID)
		if err != nil {
			t.Fatalf("logs: %v", err)
		}
		for _, entry := range entries {
			if strings.Contains(entry.Message, "deinit:disable") {
				length = len(entries)
				return true
			}
		}
		return false
	}, "disable hook log line lands")
	return length
}

// hookDeinitEntry polls plugin storage for the disable hook outcome.
func hookDeinitEntry(t *testing.T, luaService *luaplugin.Service, pluginID, providerID string) {
	t.Helper()
	testutil.Eventually(t, 10*time.Second, func() bool {
		value, err := luaService.GetStorageSQLite(context.Background(), pluginID, "hooks", "deinit")
		if err != nil {
			t.Fatalf("storage read: %v", err)
		}
		mapped, ok := value.(map[string]any)
		return ok && mapped["reason"] == "disable" && mapped["provider"] == providerID
	}, "deinitialize runs on provider disable")
}

func TestDisableTransitionFiresDeinitializeOnce(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	eventsService, err := events.New(database, 3)
	if err != nil {
		t.Fatalf("new events service: %v", err)
	}
	luaService.SetLogger(slog.New(logging.NewEventsHandler(io.Discard, slog.LevelDebug, eventsService)))
	service := NewGorm(database)
	service.SetLuaService(luaService)
	record, err := luaService.InstallSQLite(ctx, []byte(disableHookPluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	created, err := service.Create(ctx, CreateOptions{Name: "Hooked", TypeKey: "disable-hooks-type"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	disabled := true
	if _, err := service.Update(ctx, created.ID, UpdateOptions{Name: "Hooked", Disabled: &disabled}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	hookDeinitEntry(t, luaService, record.ID, created.ID)
	before := hookDeinitLogLength(t, luaService, record.ID)
	if _, err := service.Update(ctx, created.ID, UpdateOptions{Name: "Hooked", Disabled: &disabled}); err != nil {
		t.Fatalf("repeat disable: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	afterEntries, err := luaService.Logs(ctx, record.ID)
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	for _, entry := range afterEntries[before:] {
		if strings.Contains(entry.Message, "deinit:disable") {
			afterReread, err := luaService.Logs(ctx, record.ID)
			if err != nil {
				t.Fatalf("logs: %v", err)
			}
			t.Fatalf("repeat disable must not refire the hook: %+v", afterReread)
		}
	}
}
