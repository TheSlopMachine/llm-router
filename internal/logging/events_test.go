package logging

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
)

func openEventsService(t *testing.T) *events.Service {
	t.Helper()
	directory := t.TempDir()
	database, err := db.OpenSQLite(
		context.Background(),
		filepath.Join(directory, "logging.sqlite3"),
		filepath.Join(directory, "logging.cache.sqlite3"),
		filepath.Join(directory, "logging.events.sqlite3"),
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		database.Close()
	})
	service, err := events.New(database, 3)
	if err != nil {
		t.Fatalf("new events service: %v", err)
	}
	return service
}

func TestEventsHandlerHonorsLevel(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelWarn, service)
	if handler.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("Enabled reports true below the level")
	}
	if !handler.Enabled(context.Background(), slog.LevelWarn) {
		t.Fatal("Enabled reports false at the level")
	}
	logger := slog.New(handler)
	logger.Debug("debug line", "key", "debug-value")
	logger.Info("info line")
	logger.Warn("warn line")
	logger.Error("error line")
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := service.Query(context.Background(), events.Query{Limit: 10})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if len(entries) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entries hold %d rows, want 2", len(entries))
		}
		time.Sleep(10 * time.Millisecond)
	}
	display := buffer.String()
	if strings.Contains(display, "debug line") || strings.Contains(display, "info line") {
		t.Fatalf("display shows filtered lines: %q", display)
	}
	if !strings.Contains(display, "warn line") || !strings.Contains(display, "error line") {
		t.Fatalf("display misses kept lines: %q", display)
	}
}

func TestEventsHandlerDropsDirectHandleBelowLevel(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelWarn, service)
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "quiet line", 0)
	if err := handler.Handle(context.Background(), record); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !handler.Drain(5 * time.Second) {
		t.Fatal("queue did not drain within 5s")
	}
	entries, err := service.Query(context.Background(), events.Query{Limit: 10})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries hold %d rows, want 0", len(entries))
	}
	if buffer.Len() != 0 {
		t.Fatalf("display shows filtered line: %q", buffer.String())
	}
}

func TestEventsHandlerKeepsBracketFormat(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelDebug, service)
	record := slog.NewRecord(time.Date(2026, 9, 25, 12, 22, 15, 0, time.Local), slog.LevelWarn, "all credentials failed", 0)
	if err := handler.Handle(context.Background(), record); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.HasPrefix(buffer.String(), "[WARN][25.09.2026 12:22:15.000] all credentials failed") {
		t.Fatalf("unexpected line %q", buffer.String())
	}
}

func TestEventsHandlerDrainEmptiesQueue(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelError, service)
	logger := slog.New(handler)
	for i := 0; i < 5; i++ {
		logger.Error("drain line")
	}
	if !handler.Drain(5 * time.Second) {
		t.Fatal("queue did not drain within 5s")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := service.Query(context.Background(), events.Query{Limit: 10})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if len(entries) == 5 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("entries hold %d rows, want 5 after drain", len(entries))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEventsHandlerSetServiceIsRaceFreeAndVisibleToDerivedLoggers(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelError, nil)
	childLogger := slog.New(handler).With("component", "child")

	var waitGroup sync.WaitGroup
	waitGroup.Add(2)
	go func() {
		defer waitGroup.Done()
		for i := 0; i < 50; i++ {
			childLogger.Error("race test line")
		}
	}()
	go func() {
		defer waitGroup.Done()
		time.Sleep(time.Millisecond)
		handler.SetService(service)
	}()
	waitGroup.Wait()

	childLogger.Error("after wire line")
	if !handler.Drain(5 * time.Second) {
		t.Fatal("queue did not drain within 5s")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := service.Query(context.Background(), events.Query{Limit: 100})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		for _, entry := range entries {
			if entry.Message == "after wire line" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("derived logger created before SetService dropped event: got %d entries", len(entries))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEventsHandlerSetLevelUpdatesClones(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelError, service)
	attrChild := slog.New(handler).With("component", "attrs")
	groupChild := slog.New(handler).WithGroup("group")

	attrChild.Info("dropped info")
	groupChild.Debug("dropped debug")
	if handler.Level() != slog.LevelError {
		t.Fatalf("Level() = %v, want error", handler.Level())
	}

	handler.SetLevel(slog.LevelDebug)
	attrChild.Info("kept info")
	groupChild.Debug("kept debug")

	var waitGroup sync.WaitGroup
	waitGroup.Add(2)
	go func() {
		defer waitGroup.Done()
		for i := 0; i < 50; i++ {
			attrChild.Debug("concurrent debug")
		}
	}()
	go func() {
		defer waitGroup.Done()
		for i := 0; i < 50; i++ {
			if i%2 == 0 {
				handler.SetLevel(slog.LevelWarn)
			} else {
				handler.SetLevel(slog.LevelDebug)
			}
		}
	}()
	waitGroup.Wait()

	if !handler.Drain(5 * time.Second) {
		t.Fatal("queue did not drain within 5s")
	}
	display := buffer.String()
	if strings.Contains(display, "dropped info") || strings.Contains(display, "dropped debug") {
		t.Fatalf("display contains records logged below initial level: %q", display)
	}
	if !strings.Contains(display, "kept info") || !strings.Contains(display, "kept debug") {
		t.Fatalf("display misses records logged after SetLevel(debug): %q", display)
	}
}
