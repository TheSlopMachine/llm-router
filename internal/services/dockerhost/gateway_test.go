package dockerhost

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// A plugin container created before its network was removed is replaced by
// the next ensure and ends on the live network.
func TestEnsureReplacesContainerOnRemovedNetwork(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	spec := ContainerSpec{Image: "node:20-alpine"}
	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	networkName := current.networkName(policy.PluginID, "")
	oldNetwork, err := current.client.NetworkInspect(ctx, networkName)
	if err != nil {
		t.Fatalf("inspect network: %v", err)
	}
	if err := current.client.ContainerStop(ctx, current.gatewayName(policy.PluginID), 1); err != nil {
		t.Fatalf("stop gateway: %v", err)
	}
	if err := current.client.ContainerStop(ctx, current.netnsName(policy.PluginID, target{key: "web"}), 1); err != nil {
		t.Fatalf("stop netns: %v", err)
	}
	if err := current.client.NetworkRemove(ctx, oldNetwork.ID); err != nil {
		t.Fatalf("remove network under the created container: %v", err)
	}

	if _, err := service.Ensure(ctx, policy, "web", spec); err != nil {
		t.Fatalf("ensure after network removal: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	container := daemon.container(current.containerName(policy.PluginID, target{key: "web"}))
	if container == nil {
		t.Fatal("container is missing")
	}
	for networkID := range container.endpoints {
		if daemon.network(networkID) == nil {
			t.Fatalf("container endpoint points at removed network %s", networkID)
		}
	}
}

// A stopped gateway keeps the endpoint of a network that was removed under
// it: the daemon only refuses to remove a network with running endpoints. The
// next ensure replaces the gateway and keeps the proxy token.
func TestEnsureGatewayReplacesStaleNetworkAttachment(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	networkName := current.networkName(policy.PluginID, "")
	networkLabels := current.ownerLabels(policy.PluginID, roleNetwork)

	oldNetwork, err := service.ensureNetwork(ctx, current, networkName, true, networkLabels)
	if err != nil {
		t.Fatalf("ensure network: %v", err)
	}
	first, err := service.ensureGateway(ctx, current, policy, oldNetwork)
	if err != nil {
		t.Fatalf("first gateway: %v", err)
	}
	if err := current.client.ContainerStop(ctx, first.id, 1); err != nil {
		t.Fatalf("stop gateway: %v", err)
	}
	if err := current.client.NetworkRemove(ctx, oldNetwork); err != nil {
		t.Fatalf("remove network under the stopped gateway: %v", err)
	}
	newNetwork, err := service.ensureNetwork(ctx, current, networkName, true, networkLabels)
	if err != nil {
		t.Fatalf("recreate network: %v", err)
	}

	second, err := service.ensureGateway(ctx, current, policy, newNetwork)
	if err != nil {
		t.Fatalf("gateway after network replacement: %v", err)
	}
	if second.token != first.token {
		t.Fatal("replacement changed the proxy token")
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	gateway := daemon.container(current.gatewayName(policy.PluginID))
	if gateway == nil || !gateway.running {
		t.Fatalf("gateway is not running: %+v", gateway)
	}
	if len(gateway.endpoints) != 2 {
		t.Fatalf("gateway endpoints %v, want egress and plugin network", gateway.endpoints)
	}
	for networkID, name := range gateway.endpoints {
		if daemon.network(networkID) == nil {
			t.Fatalf("gateway endpoint %s points at removed network %s", name, networkID)
		}
	}
}

// An ensure that still holds a session that resetSession replaced starts
// no uplink: its supervisor would hold the closed client, and every later
// ensure would find the entry and keep it.
func TestUplinkEnsureSkipsReplacedSession(t *testing.T) {
	service, current, _ := newFakeSession(t)
	policy := testPolicy(t)
	service.resetSession()
	service.uplink.ensure(current, policy)
	service.uplink.mu.Lock()
	_, stale := service.uplink.entries[policy.PluginID]
	service.uplink.mu.Unlock()
	if stale {
		t.Fatal("ensure started an uplink on a replaced session")
	}

	next := *current
	service.sessionMu.Lock()
	service.current = &next
	service.sessionMu.Unlock()
	service.uplink.ensure(&next, policy)
	service.uplink.mu.Lock()
	_, started := service.uplink.entries[policy.PluginID]
	service.uplink.mu.Unlock()
	if !started {
		t.Fatal("ensure started no uplink on the live session")
	}
}

// A client for a target that does not exist leaves no cached transport.
func TestOpenHTTPCachesNoTransportForMissingTarget(t *testing.T) {
	service, _, _ := newFakeSession(t)
	policy := testPolicy(t)
	opened, err := service.OpenHTTP(policy, "missing", 8080, 5*time.Second)
	if err != nil {
		t.Fatalf("open http: %v", err)
	}
	response, err := opened.Client.Get(opened.BaseURL + "/")
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("request to a missing container succeeded")
	}
	if fault, ok := AsFault(err); !ok || fault.Reason != ReasonNotFound {
		t.Fatalf("request error = %v, want a not found fault", err)
	}
	service.transportsMu.Lock()
	count := len(service.transports)
	service.transportsMu.Unlock()
	if count != 0 {
		t.Fatalf("transports kept %d entries for a missing target", count)
	}
}

func TestGatewayPayloadAndRootfsZstd(t *testing.T) {
	entries, err := fs.ReadDir(payloadFiles, "payload")
	if err != nil {
		t.Fatalf("read embedded payload dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".gz") {
			t.Fatalf("unexpected legacy gzip payload %q embedded", entry.Name())
		}
	}

	rawBinary := []byte("ELF-mock-gateway-binary-contents")
	var compressed bytes.Buffer
	encoder, err := zstd.NewWriter(&compressed, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("new zstd encoder: %v", err)
	}
	if _, err := encoder.Write(rawBinary); err != nil {
		t.Fatalf("encode zstd payload: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close zstd encoder: %v", err)
	}

	tarball, err := gatewayRootfs(compressed.Bytes())
	if err != nil {
		t.Fatalf("gatewayRootfs: %v", err)
	}
	tarReader := tar.NewReader(bytes.NewReader(tarball))
	header, err := tarReader.Next()
	if err != nil {
		t.Fatalf("read tar header: %v", err)
	}
	if header.Name != strings.TrimPrefix(gatewayBinaryPath, "/") || header.Mode != 0o755 {
		t.Fatalf("unexpected header: name=%q mode=%o", header.Name, header.Mode)
	}
	unpacked, err := io.ReadAll(tarReader)
	if err != nil {
		t.Fatalf("read tar body: %v", err)
	}
	if !bytes.Equal(unpacked, rawBinary) {
		t.Fatalf("unpacked binary = %q, want %q", unpacked, rawBinary)
	}
}
