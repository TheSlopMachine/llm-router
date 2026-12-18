package dockerhost

import (
	"bufio"
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
)

// steppedRoutes answers the first lookup only after release closes, with
// the routes read before a change; later lookups answer the new routes.
type steppedRoutes struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (routes *steppedRoutes) RouteModes(context.Context, string) (map[string]string, string, error) {
	routes.mu.Lock()
	routes.calls++
	call := routes.calls
	routes.mu.Unlock()
	if call == 1 {
		close(routes.started)
		<-routes.release
		return map[string]string{"provider": "old"}, "", nil
	}
	return map[string]string{"provider": "new"}, "", nil
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (writer *lockedBuffer) Write(p []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.buffer.Write(p)
}

// A push that read the routes before a change must not land after the push
// that read them after it.
func TestPolicyPushesLandInLookupOrder(t *testing.T) {
	routes := &steppedRoutes{started: make(chan struct{}), release: make(chan struct{})}
	service := &Service{}
	service.SetRoutePolicyProvider(routes)
	manager := newUplinkManager(service)
	control := &lockedBuffer{}
	entry := &gatewayUplink{pluginID: "plugin", control: control}

	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		manager.pushPolicy(context.Background(), entry)
	}()
	<-routes.started
	go func() {
		defer group.Done()
		manager.pushPolicy(context.Background(), entry)
	}()
	time.Sleep(50 * time.Millisecond)
	close(routes.release)
	group.Wait()

	reader := bufio.NewReader(bytes.NewReader(control.buffer.Bytes()))
	var last dockergateway.ControlMessage
	for {
		var message dockergateway.ControlMessage
		if err := dockergateway.ReadFrame(reader, &message); err != nil {
			break
		}
		last = message
	}
	if last.Routes["provider"] != "new" {
		t.Fatalf("last pushed routes = %v, want the new routes", last.Routes)
	}
}
