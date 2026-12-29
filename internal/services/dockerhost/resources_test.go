package dockerhost

import (
	"context"
	"errors"
	"testing"
)

func TestEnsureUpdatesResourcesInPlace(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	spec := ContainerSpec{Image: "node:20-alpine", MemoryLimitMB: 256, CPULimit: 1}
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	name := current.containerName(policy.PluginID, target{key: "web"})
	daemon.mu.Lock()
	first := daemon.container(name)
	firstID := first.id
	if first.memory != 256<<20 || first.nanoCPUs != 1_000_000_000 {
		t.Fatalf("create resources memory=%d nano=%d", first.memory, first.nanoCPUs)
	}
	daemon.mu.Unlock()

	spec.MemoryLimitMB = 384
	spec.CPULimit = 1.5
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("resource ensure: %v", err)
	}
	daemon.mu.Lock()
	updated := daemon.container(name)
	daemon.mu.Unlock()
	if updated == nil || updated.id != firstID {
		t.Fatalf("container recreated: %+v", updated)
	}
	if updated.memory != 384<<20 || updated.nanoCPUs != 1_500_000_000 {
		t.Fatalf("updated resources memory=%d nano=%d", updated.memory, updated.nanoCPUs)
	}
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("later ensure: %v", err)
	}
	daemon.mu.Lock()
	again := daemon.container(name)
	daemon.mu.Unlock()
	if again.id != firstID {
		t.Fatal("later Ensure recreated the container")
	}
}

func TestEnsureMemoryShrinkFailureDoesNotRecreate(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	spec := ContainerSpec{Image: "node:20-alpine", MemoryLimitMB: 512, CPULimit: 1}
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	name := current.containerName(policy.PluginID, target{key: "web"})
	daemon.mu.Lock()
	firstID := daemon.container(name).id
	daemon.updateError = errors.New("cannot shrink memory")
	daemon.mu.Unlock()

	spec.MemoryLimitMB = 256
	if _, err := service.Ensure(ctx, policy, "web", spec); err == nil {
		t.Fatal("expected shrink failure")
	}
	daemon.mu.Lock()
	kept := daemon.container(name)
	daemon.mu.Unlock()
	if kept == nil || kept.id != firstID {
		t.Fatalf("container recreated after shrink failure: %+v", kept)
	}
	if kept.memory != 512<<20 {
		t.Fatalf("memory = %d, want previous 512 MiB", kept.memory)
	}
}

func TestConfigurableEnsureRejectsUndeclaredKey(t *testing.T) {
	ctx := context.Background()
	service, _, _ := newFakeSession(t)
	policy := testPolicy(t)
	policy.Configurable = true
	policy.Allocated = map[string]AllocatedLimit{
		"web": {MemoryBytes: 256 << 20, MemoryLimitMB: 256, CPU: 1, CPUMillicores: 1000},
	}
	policy.Directives.MemoryLimitMB = 512
	policy.Directives.CPULimit = 1.5
	if _, err := service.Ensure(ctx, policy, "other", ContainerSpec{Image: "node:20-alpine"}); err == nil {
		t.Fatal("undeclared key succeeded")
	}
	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine"}); err != nil {
		t.Fatalf("declared key: %v", err)
	}
}

func TestApplyResourcesSkipsForeignContainers(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	current.instanceID = "router-a"
	policy := testPolicy(t)
	policy.Configurable = true
	policy.Allocated = map[string]AllocatedLimit{
		"web": {MemoryBytes: 512 << 20, MemoryLimitMB: 512, CPU: 2, CPUMillicores: 2000},
	}
	daemon.mu.Lock()
	daemon.containers["foreign-id"] = &fakeContainer{
		id:   "foreign-id",
		name: "foreign",
		labels: map[string]string{
			labelNamespace: current.namespace,
			labelInstance:  "router-b",
			labelPlugin:    policy.PluginID,
			labelRole:      roleContainer,
			labelKey:       "web",
		},
		memory:   256 << 20,
		nanoCPUs: 1_000_000_000,
	}
	daemon.mu.Unlock()
	if err := service.ApplyResources(ctx, policy); err != nil {
		t.Fatalf("ApplyResources: %v", err)
	}
	daemon.mu.Lock()
	foreign := daemon.containers["foreign-id"]
	daemon.mu.Unlock()
	if foreign.memory != 256<<20 || foreign.nanoCPUs != 1_000_000_000 {
		t.Fatalf("foreign container modified: memory=%d nano=%d", foreign.memory, foreign.nanoCPUs)
	}
}
