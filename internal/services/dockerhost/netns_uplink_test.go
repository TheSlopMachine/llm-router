package dockerhost

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

type mockDockerProxyRouter struct {
	dialedTarget string
	dialedRoute  string
	echoAddr     string
}

func (m *mockDockerProxyRouter) DialRoute(_ context.Context, providerID string, allowList netguard.HostAllowList, targetAddr string) (net.Conn, string, error) {
	m.dialedRoute = providerID
	m.dialedTarget = targetAddr
	if err := allowList.Check(strings.Split(targetAddr, ":")[0]); err != nil {
		return nil, "", err
	}
	c, err := net.Dial("tcp", m.echoAddr)
	return c, "http://proxy.local:8080", err
}

func TestEnsureCreatesNetnsSidecarAndUnprivilegedWorkload(t *testing.T) {
	ctx := context.Background()
	service, current, daemon := newFakeSession(t)
	policy := testPolicy(t)
	policy.Directives.ContainerLimit = 1
	policy.DefaultProviderID = "prov-docker"

	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine", Ports: []int{8080}}); err != nil {
		t.Fatalf("ensure: %v", err)
	}

	daemon.mu.Lock()
	netns := daemon.container(current.netnsName(policy.PluginID, target{key: "web"}))
	workload := daemon.container(current.containerName(policy.PluginID, target{key: "web"}))
	daemon.mu.Unlock()
	if netns == nil || workload == nil {
		t.Fatalf("missing containers: netns=%v workload=%v", netns != nil, workload != nil)
	}
	if netns.labels[labelRole] != roleNetns {
		t.Fatalf("netns role=%q, want %q", netns.labels[labelRole], roleNetns)
	}
	if len(netns.endpoints) == 0 {
		t.Fatalf("netns must attach to plugin network")
	}
	if len(workload.endpoints) != 0 {
		t.Fatalf("workload must attach via container: network mode without own network endpoints, got %v", workload.endpoints)
	}
	if workload.labels[labelRouteKey] != "prov-docker" {
		t.Fatalf("workload route key=%q, want prov-docker", workload.labels[labelRouteKey])
	}
	if workload.labels[labelPorts] != "8080" {
		t.Fatalf("workload ports=%q, want 8080", workload.labels[labelPorts])
	}

	// ContainerLimit=1 must still allow the single workload container (netns does not count).
	if _, err := service.Ensure(ctx, policy, "web", ContainerSpec{Image: "node:20-alpine", Ports: []int{8080}}); err != nil {
		t.Fatalf("re-ensure within limit=1: %v", err)
	}
}

func TestUplinkHandleGatewayStreamDialsProxyRouter(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	service, _, _ := newFakeSession(t)
	router := &mockDockerProxyRouter{echoAddr: echoLn.Addr().String()}
	service.SetProxyRouter(router)

	entry := &gatewayUplink{
		pluginID:  "example/mock",
		allowList: netguard.NewHostAllowList([]string{"api.example.com"}),
	}

	clientSide, serverSide := net.Pipe()
	go service.uplink.handleGatewayStream(context.Background(), entry, serverSide)

	if err := dockergateway.WriteFrame(clientSide, dockergateway.StreamHeader{
		Kind:     dockergateway.StreamKindTCP,
		RouteKey: "prov-docker",
		Host:     "api.example.com",
		Port:     443,
	}); err != nil {
		t.Fatalf("write header: %v", err)
	}
	var reply dockergateway.DialReply
	if err := dockergateway.ReadFrame(bufio.NewReader(clientSide), &reply); err != nil || !reply.OK {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	_, _ = io.WriteString(clientSide, "ok")
	var out [2]byte
	if _, err := io.ReadFull(clientSide, out[:]); err != nil {
		t.Fatalf("read: %v", err)
	}
	clientSide.Close()
	if string(out[:]) != "ok" || router.dialedRoute != "prov-docker" || router.dialedTarget != "api.example.com:443" {
		t.Fatalf("unexpected route result: out=%q route=%q target=%q", string(out[:]), router.dialedRoute, router.dialedTarget)
	}
}
