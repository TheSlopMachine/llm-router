package logging

import (
	"bytes"
	"log/slog"
	"testing"
	"time"
)

func TestEventsHandlerCloseStopsWriter(t *testing.T) {
	service := openEventsService(t)
	var buffer bytes.Buffer
	handler := NewEventsHandler(&buffer, slog.LevelError, service)
	child := handler.WithAttrs([]slog.Attr{slog.String("component", "child")}).(*EventsHandler)
	logger := slog.New(child)
	logger.Error("before close")
	if !handler.Drain(5 * time.Second) {
		t.Fatal("queue did not drain")
	}
	handler.Close()
	handler.Close()
	logger.Error("after close")
	if !handler.Drain(time.Second) {
		t.Fatal("drain after close")
	}
}
