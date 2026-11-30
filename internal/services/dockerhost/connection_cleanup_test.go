package dockerhost

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// seedNamespace puts one object of each kind into the fake daemon under a
// namespace: a plugin container, its gateway, the egress network, a volume
// and the built gateway image.
func seedNamespace(daemon *fakeDaemon, namespace string) {
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	plugin := map[string]string{labelNamespace: namespace, labelPlugin: "plugin-a", labelRole: roleContainer}
	gatewayLabels := map[string]string{labelNamespace: namespace, labelPlugin: "plugin-a", labelRole: roleGateway}
	egress := map[string]string{labelNamespace: namespace, labelRole: roleEgress}
	network := &fakeNetwork{id: daemon.nextID("net"), name: namespace + "-egress", labels: egress}
	daemon.networks[network.id] = network
	for name, labels := range map[string]map[string]string{namespace + "-workload": plugin, namespace + "-gateway": gatewayLabels} {
		container := &fakeContainer{id: daemon.nextID("container"), name: name, labels: labels, running: true, endpoints: map[string]string{network.id: network.name}}
		daemon.containers[container.id] = container
	}
	daemon.volumes[namespace+"-data"] = map[string]string{labelNamespace: namespace, labelPlugin: "plugin-a"}
	daemon.builtImages[daemon.nextID("image")] = map[string]string{labelNamespace: namespace, labelRole: roleImage}
}

// namespaceObjects counts the fake daemon objects of a namespace.
func namespaceObjects(daemon *fakeDaemon, namespace string) int {
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	count := 0
	for _, container := range daemon.containers {
		if container.labels[labelNamespace] == namespace {
			count++
		}
	}
	for _, network := range daemon.networks {
		if network.labels[labelNamespace] == namespace {
			count++
		}
	}
	for _, labels := range slices.Concat(mapValues(daemon.volumes), mapValues(daemon.builtImages)) {
		if labels[labelNamespace] == namespace {
			count++
		}
	}
	return count
}

func mapValues(values map[string]map[string]string) []map[string]string {
	listed := make([]map[string]string, 0, len(values))
	for _, value := range values {
		listed = append(listed, value)
	}
	return listed
}

// Leaving a host removes every object of the namespace there before the
// connection goes. Edits that keep endpoint and namespace remove nothing,
// and other namespaces on the host stay.
func TestLeavingConnectionRemovesNamespaceObjects(t *testing.T) {
	ctx := context.Background()
	daemon, endpoint := serveFakeDaemon(t)
	service := New(testutil.SetupTestSQLite(t))
	t.Cleanup(service.Close)
	connection := ConnectionUpdate{Endpoint: endpoint.String(), Namespace: "test"}
	if _, err := service.PutConnection(ctx, connection, RemoveHostObjects); err != nil {
		t.Fatalf("store connection: %v", err)
	}
	seedNamespace(daemon, "test")
	seedNamespace(daemon, "other")

	connection.DialMode = DialModeRelay
	if _, err := service.PutConnection(ctx, connection, RemoveHostObjects); err != nil {
		t.Fatalf("change dial mode: %v", err)
	}
	if count := namespaceObjects(daemon, "test"); count != 5 {
		t.Fatalf("a dial mode change left %d of 5 objects", count)
	}

	connection.Namespace = "renamed"
	if _, err := service.PutConnection(ctx, connection, RemoveHostObjects); err != nil {
		t.Fatalf("change namespace: %v", err)
	}
	if count := namespaceObjects(daemon, "test"); count != 0 {
		t.Fatalf("a namespace change left %d objects of the old namespace", count)
	}

	seedNamespace(daemon, "renamed")
	stored, err := service.PutConnection(ctx, ConnectionUpdate{}, RemoveHostObjects)
	if err != nil {
		t.Fatalf("remove connection: %v", err)
	}
	if stored.Endpoint != "" {
		t.Fatalf("endpoint after removal = %q", stored.Endpoint)
	}
	if count := namespaceObjects(daemon, "renamed"); count != 0 {
		t.Fatalf("removing the connection left %d objects", count)
	}
	if count := namespaceObjects(daemon, "other"); count != 5 {
		t.Fatalf("another namespace kept %d of 5 objects", count)
	}
}

// A host that cannot be reached keeps the stored connection, unless the
// operator leaves its objects.
func TestUnreachableHostKeepsConnection(t *testing.T) {
	ctx := context.Background()
	service := New(testutil.SetupTestSQLite(t))
	t.Cleanup(service.Close)
	if _, err := service.PutConnection(ctx, ConnectionUpdate{Endpoint: "tcp://127.0.0.1:1"}, RemoveHostObjects); err != nil {
		t.Fatalf("store connection: %v", err)
	}
	for _, update := range []ConnectionUpdate{{}, {Endpoint: "tcp://127.0.0.1:2"}} {
		if _, err := service.PutConnection(ctx, update, RemoveHostObjects); !errors.Is(err, ErrHostCleanup) {
			t.Fatalf("leave %q = %v, want ErrHostCleanup", update.Endpoint, err)
		}
		stored, err := service.Connection(ctx)
		if err != nil || stored.Endpoint != "tcp://127.0.0.1:1" {
			t.Fatalf("connection after a failed cleanup = %q, %v", stored.Endpoint, err)
		}
	}
	stored, err := service.PutConnection(ctx, ConnectionUpdate{}, LeaveHostObjects)
	if err != nil || stored.Endpoint != "" {
		t.Fatalf("leave the objects = %q, %v", stored.Endpoint, err)
	}
}
