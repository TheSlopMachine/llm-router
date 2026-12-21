package dockerhost

import (
	"context"
	"testing"
)

// Routers that share a Docker host may share a namespace. The sweep of one
// must never touch what another created, nor objects from before instance
// labels, and it never removes volumes: they hold sign-ins and other data.
func TestSweepRemovesOnlyOwnObjectsAndKeepsVolumes(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	current.instanceID = "self"
	policy := testPolicy(t)
	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine"}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	own := current.containerName(policy.PluginID, target{key: "web"})
	volume := current.volumeName(policy.PluginID, "web", "data")

	daemon.mu.Lock()
	daemon.volumes[volume] = current.ownerLabels(policy.PluginID, roleVolume)
	daemon.containers["foreign"] = &fakeContainer{id: "foreign", name: "foreign", labels: map[string]string{
		labelNamespace: "test", labelInstance: "other", labelPlugin: "acme/other", labelRole: roleContainer,
	}}
	daemon.containers["legacy"] = &fakeContainer{id: "legacy", name: "legacy", labels: map[string]string{
		labelNamespace: "test", labelPlugin: "acme/legacy", labelRole: roleContainer,
	}}
	daemon.volumes["foreign-volume"] = map[string]string{labelNamespace: "test", labelInstance: "other", labelPlugin: "acme/other", labelRole: roleVolume}
	daemon.mu.Unlock()

	service.SetPolicySource(func(context.Context) ([]Policy, error) { return []Policy{}, nil })
	if err := service.Sweep(ctx); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if daemon.container(own) != nil {
		t.Error("container of an uninstalled plugin of this router survived the sweep")
	}
	if _, kept := daemon.volumes[volume]; !kept {
		t.Error("the sweep removed a volume")
	}
	if daemon.container("foreign") == nil {
		t.Error("the sweep removed a container of another router")
	}
	if daemon.container("legacy") == nil {
		t.Error("the sweep removed a container without an instance label")
	}
	if _, kept := daemon.volumes["foreign-volume"]; !kept {
		t.Error("the sweep removed a volume of another router")
	}
}

// A plugin without a Docker table, such as a 2.x plugin the router cannot
// read, is still installed: the sweep keeps its objects.
func TestSweepKeepsObjectsOfInstalledPluginWithoutDockerTable(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	current.instanceID = "self"
	policy := testPolicy(t)
	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine"}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	service.SetPolicySource(func(context.Context) ([]Policy, error) {
		return []Policy{{PluginID: policy.PluginID}}, nil
	})
	if err := service.Sweep(ctx); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if daemon.container(current.containerName(policy.PluginID, target{key: "web"})) == nil {
		t.Error("the sweep removed the container of an installed plugin")
	}
}

// Shutdown stops only this router's containers.
func TestStopAllLeavesForeignContainers(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	current.instanceID = "self"
	daemon.mu.Lock()
	daemon.containers["foreign"] = &fakeContainer{id: "foreign", name: "foreign", running: true, labels: map[string]string{
		labelNamespace: "test", labelInstance: "other", labelPlugin: "acme/other", labelRole: roleContainer,
	}}
	daemon.mu.Unlock()
	if err := service.StopAll(ctx); err != nil {
		t.Fatalf("stop all: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if !daemon.container("foreign").running {
		t.Error("shutdown stopped a container of another router")
	}
}
