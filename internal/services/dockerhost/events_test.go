package dockerhost

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

// The hook hears the containers of plugins only, and the stream ends with
// the session.
func TestContainerEventsReachTheHook(t *testing.T) {
	service, current, daemon := newFakeSession(t)
	changed := make(chan string, 8)
	service.SetContainerChangedHook(func(pluginID string) { changed <- pluginID })
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		service.watchContainers(t.Context())
	}()

	emit := func(labels map[string]string) {
		t.Helper()
		event := dockerengine.ContainerEvent{Action: "start"}
		event.Actor.Attributes = labels
		select {
		case daemon.events <- event:
		case <-time.After(10 * time.Second):
			t.Fatal("nobody reads the event stream")
		}
	}
	emit(map[string]string{labelNamespace: "test", labelRole: roleGateway, labelPlugin: "plugin-a"})
	emit(map[string]string{labelNamespace: "other", labelRole: roleContainer, labelPlugin: "plugin-b"})
	emit(map[string]string{labelNamespace: "test", labelRole: roleContainer, labelPlugin: "plugin-c"})
	select {
	case pluginID := <-changed:
		if pluginID != "plugin-c" {
			t.Fatalf("the hook heard %q, want plugin-c", pluginID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hook heard nothing")
	}

	streamEnded := make(chan error, 1)
	go func() { streamEnded <- service.streamContainerEvents(context.Background(), current) }()
	current.end()
	select {
	case <-streamEnded:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream outlives its session")
	}
}
