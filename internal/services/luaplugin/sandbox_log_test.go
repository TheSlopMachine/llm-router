package luaplugin

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/logging"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
)

// pluginLogger builds the router logger a plugin log line goes through: the
// events handler persists into the service's events database.
func pluginLogger(service *Service, level slog.Level) (*slog.Logger, *logging.EventsHandler) {
	handler := logging.NewEventsHandler(io.Discard, level, service.eventsService)
	return slog.New(handler), handler
}

func runLogSnippet(t *testing.T, logger *slog.Logger, pluginID, typeKey, snippet string) {
	t.Helper()
	state := newSandboxState(&executionContext{
		pluginID: pluginID,
		typeKey:  typeKey,
		logger:   logger,
	})
	defer state.Close()
	if err := state.DoString(snippet); err != nil {
		t.Fatalf("run snippet: %v", err)
	}
}

// pluginLogEntries waits until the handler persisted want rows, then
// returns every row of the plugin. An extra row that arrives late fails the
// caller's own count check.
func pluginLogEntries(t *testing.T, service *Service, handler *logging.EventsHandler, pluginID string, want int) []LogEntry {
	t.Helper()
	if !handler.Drain(5 * time.Second) {
		t.Fatal("events queue did not drain")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := service.Logs(context.Background(), pluginID)
		if err != nil {
			t.Fatalf("logs: %v", err)
		}
		if len(entries) >= want || time.Now().After(deadline) {
			return entries
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLogPersistsOnceWithSeverityAndKeys(t *testing.T) {
	service := setupService(t)
	logger, handler := pluginLogger(service, slog.LevelDebug)
	runLogSnippet(t, logger, "plugin-one", "log-type", `llm_router.log("warn", "rate limited", { provider = "openai" })`)
	entries := pluginLogEntries(t, service, handler, "plugin-one", 1)
	if len(entries) != 1 {
		t.Fatalf("entries hold %d rows, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Severity != events.SeverityWarn || entry.Message != "Rate limited" {
		t.Errorf("unexpected entry %+v", entry)
	}
	if entry.Keys["provider"] != "openai" || entry.Keys["plugin"] != "plugin-one" || entry.Keys["type"] != "log-type" {
		t.Errorf("unexpected keys %+v", entry.Keys)
	}
}

func TestLogMapsFatalSeverity(t *testing.T) {
	service := setupService(t)
	logger, handler := pluginLogger(service, slog.LevelDebug)
	runLogSnippet(t, logger, "plugin-five", "log-type", `llm_router.log("critical", "plugin cannot continue")`)
	entries := pluginLogEntries(t, service, handler, "plugin-five", 1)
	if len(entries) != 1 || entries[0].Severity != events.SeverityFatal {
		t.Fatalf("unexpected entries %+v", entries)
	}
}

func TestPrintShimsInfoSeverityVerbatim(t *testing.T) {
	service := setupService(t)
	logger, handler := pluginLogger(service, slog.LevelDebug)
	runLogSnippet(t, logger, "plugin-two", "print-type", `print("a", "b")`)
	entries := pluginLogEntries(t, service, handler, "plugin-two", 1)
	if len(entries) != 1 {
		t.Fatalf("entries hold %d rows, want 1", len(entries))
	}
	if entries[0].Severity != events.SeverityInfo || entries[0].Message != "a\tb" {
		t.Errorf("unexpected entry %+v", entries[0])
	}
	if entries[0].Keys["type"] != "print-type" {
		t.Errorf("unexpected keys %+v", entries[0].Keys)
	}
}

func TestLogHonorsLoggerLevel(t *testing.T) {
	service := setupService(t)
	logger, handler := pluginLogger(service, slog.LevelWarn)
	runLogSnippet(t, logger, "plugin-four", "log-type", `
llm_router.log("debug", "quiet debug")
llm_router.log("info", "quiet info")
llm_router.log("warn", "kept warn")
llm_router.log("error", "kept error")`)
	entries := pluginLogEntries(t, service, handler, "plugin-four", 2)
	if len(entries) != 2 {
		t.Fatalf("entries hold %d rows, want 2", len(entries))
	}
	for _, entry := range entries {
		if entry.Message != "Kept warn" && entry.Message != "Kept error" {
			t.Errorf("unexpected entry %+v", entry)
		}
	}
}

func TestLogRejectsBadInput(t *testing.T) {
	service := setupService(t)
	logger, handler := pluginLogger(service, slog.LevelDebug)
	for _, snippet := range []string{
		`llm_router.log("verbose", "hi")`,
		`llm_router.log(42, "hi")`,
		`llm_router.log("info")`,
		`llm_router.log("info", "hi", { plugin = "spoof" })`,
		`llm_router.log("info", "hi", { type = "spoof" })`,
		`llm_router.log("info", "hi", "nope")`,
	} {
		state := newSandboxState(&executionContext{
			pluginID: "plugin-three",
			typeKey:  "log-type",
			logger:   logger,
		})
		err := state.DoString(snippet)
		state.Close()
		if err == nil {
			t.Errorf("snippet %s succeeded, want Lua error", snippet)
			continue
		}
		if !strings.Contains(err.Error(), "llm_router.log") {
			t.Errorf("snippet %s error %v must name llm_router.log", snippet, err)
		}
	}
	if entries := pluginLogEntries(t, service, handler, "plugin-three", 0); len(entries) != 0 {
		t.Errorf("rejected logs hold %d rows, want 0", len(entries))
	}
}
