package dockerhost

import (
	"context"
	"testing"
)

// A tag pulled again under the same name gets a new image ID. The next
// ensure replaces the container that runs the old one.
func TestEnsureReplacesContainerOfRepulledTag(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	spec := ContainerSpec{Image: "node:20-alpine"}
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	name := current.containerName(policy.PluginID, target{key: "web"})
	daemon.mu.Lock()
	first := daemon.container(name).id
	daemon.images["node:20-alpine"] = "image-2"
	daemon.mu.Unlock()

	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("ensure after the pull: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	replaced := daemon.container(name)
	if replaced == nil || replaced.id == first || replaced.imageID != "image-2" {
		t.Fatalf("container %+v, want a new one on image-2", replaced)
	}
}

// The same spec on the same image keeps its container.
func TestEnsureKeepsCurrentContainer(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	spec := ContainerSpec{Image: "node:20-alpine"}
	name := current.containerName(policy.PluginID, target{key: "web"})
	identifiers := []string{}
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
			t.Fatalf("ensure %d: %v", attempt, err)
		}
		daemon.mu.Lock()
		identifiers = append(identifiers, daemon.container(name).id)
		daemon.mu.Unlock()
	}
	if identifiers[0] != identifiers[1] {
		t.Fatalf("container replaced: %v", identifiers)
	}
}

// retireOutdated removes containers whose reference the policy no longer
// declares and containers whose image ID changed. Current containers and
// the gateway stay.
func TestRetireOutdatedRemovesOutdatedContainers(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	previous := policy
	previous.Directives.Images = append([]string{"redis:7"}, policy.Directives.Images...)
	for key, reference := range map[string]string{"current": "node:20-alpine", "repulled": "nginx:1.27-alpine", "dropped": "redis:7"} {
		if _, err := service.Ensure(ctx, previous, key, ContainerSpec{Image: reference}); err != nil {
			t.Fatalf("ensure %s: %v", key, err)
		}
	}
	daemon.mu.Lock()
	daemon.images["nginx:1.27-alpine"] = "image-2"
	daemon.mu.Unlock()

	if err := service.retireOutdated(ctx, current, policy); err != nil {
		t.Fatalf("retireOutdated: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	for key, kept := range map[string]bool{"current": true, "repulled": false, "dropped": false} {
		present := daemon.container(current.containerName(policy.PluginID, target{key: key})) != nil
		if present != kept {
			t.Errorf("container %s present = %v, want %v", key, present, kept)
		}
	}
	if daemon.container(current.gatewayName(policy.PluginID)) == nil {
		t.Error("gateway was removed")
	}
}
