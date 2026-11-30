package dockerhost

import (
	"context"
	"testing"
)

// The daemon starts on-failure containers again after its own restart.
// StopInactive stops the running containers of inactive plugins and leaves
// active plugins alone.
func TestStopInactiveStopsInactivePlugins(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine"}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	name := current.containerName(policy.PluginID, target{key: "web"})
	revive := func() {
		daemon.mu.Lock()
		defer daemon.mu.Unlock()
		daemon.container(name).running = true
	}
	running := func() bool {
		daemon.mu.Lock()
		defer daemon.mu.Unlock()
		return daemon.container(name).running
	}

	active := true
	service.SetPolicySource(func(context.Context) ([]Policy, error) {
		listed := policy
		listed.Active = active
		return []Policy{listed}, nil
	})
	revive()
	if err := service.StopInactive(ctx); err != nil {
		t.Fatalf("StopInactive with an active plugin: %v", err)
	}
	if !running() {
		t.Fatal("container of an active plugin was stopped")
	}

	active = false
	if err := service.StopInactive(ctx); err != nil {
		t.Fatalf("StopInactive with an inactive plugin: %v", err)
	}
	if running() {
		t.Fatal("container of an inactive plugin still runs")
	}
}
