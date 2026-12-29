package dockergateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func buildTestDNSQuery(name string, qtype uint16) []byte {
	pkt := make([]byte, 12)
	binary.BigEndian.PutUint16(pkt[0:2], 0x1234)
	binary.BigEndian.PutUint16(pkt[2:4], 0x0100) // RD=1
	binary.BigEndian.PutUint16(pkt[4:6], 1)      // QDCOUNT=1
	for _, label := range splitDotLabels(name) {
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, label...)
	}
	pkt = append(pkt, 0x00)
	var tail [4]byte
	binary.BigEndian.PutUint16(tail[0:2], qtype)
	binary.BigEndian.PutUint16(tail[2:4], 1) // IN
	return append(pkt, tail[:]...)
}

func splitDotLabels(name string) []string {
	var out []string
	start := 0
	for i := 0; i < len(name); i++ {
		if name[i] == '.' {
			if i > start {
				out = append(out, name[start:i])
			}
			start = i + 1
		}
	}
	if start < len(name) {
		out = append(out, name[start:])
	}
	return out
}

func TestFakeIPAndDNSServer(t *testing.T) {
	pool := NewFakeIPPool()
	var blockedHost, blockedReason string
	dns := NewDNSServer([]string{"api.example.com"}, pool, "", nil, func(host, reason string) {
		blockedHost = host
		blockedReason = reason
	})

	// 1. Allowed A query allocates Fake-IP in 198.18.0.0/15.
	respA := dns.handleQuery(context.Background(), buildTestDNSQuery("api.example.com", 1))
	if len(respA) < 16 || respA[3]&0x0F != 0 || binary.BigEndian.Uint16(respA[6:8]) != 1 {
		t.Fatalf("unexpected A response: %x", respA)
	}
	ipBytes := respA[len(respA)-4:]
	if ipBytes[0] != 198 || (ipBytes[1] != 18 && ipBytes[1] != 19) {
		t.Fatalf("Fake-IP outside 198.18.0.0/15: %v", ipBytes)
	}

	// 2. Allowed AAAA query returns empty NOERROR.
	respAAAA := dns.handleQuery(context.Background(), buildTestDNSQuery("api.example.com", 28))
	if len(respAAAA) < 12 || respAAAA[3]&0x0F != 0 || binary.BigEndian.Uint16(respAAAA[6:8]) != 0 {
		t.Fatalf("unexpected AAAA response: %x", respAAAA)
	}

	// 3. Disallowed host returns REFUSED (RCODE=5) and triggers callback.
	respBlocked := dns.handleQuery(context.Background(), buildTestDNSQuery("evil.example.org", 1))
	if len(respBlocked) < 12 || respBlocked[3]&0x0F != 5 {
		t.Fatalf("expected REFUSED (5), got %x", respBlocked)
	}
	if blockedHost != "evil.example.org" || blockedReason != "not_allowed" {
		t.Fatalf("unexpected blocked event: host=%q reason=%q", blockedHost, blockedReason)
	}

	// 4. Local hostnames return REFUSED even when hosts = { "*" }.
	wildcardDNS := NewDNSServer([]string{"*"}, NewFakeIPPool(), "", nil, func(host, reason string) {
		blockedHost = host
		blockedReason = reason
	})
	for _, localHost := range []string{"localhost", "app.localhost", "router.lan", "nas.home.arpa"} {
		blockedHost, blockedReason = "", ""
		respLocal := wildcardDNS.handleQuery(context.Background(), buildTestDNSQuery(localHost, 1))
		if len(respLocal) < 12 || respLocal[3]&0x0F != 5 {
			t.Fatalf("%s: expected REFUSED (5), got %x", localHost, respLocal)
		}
		if blockedHost != localHost || blockedReason != "not_public" {
			t.Fatalf("%s: unexpected blocked event: host=%q reason=%q", localHost, blockedHost, blockedReason)
		}
	}
}

func TestUplinkServerPolicyAndRelay(t *testing.T) {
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

	proxy := NewProxy([]string{"api.example.com"}, "tok", io.Discard)
	uplink := NewUplinkServer(proxy)

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go uplink.handleUplinkConn(ctx, serverConn)

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	clientSess, err := yamux.Client(clientConn, cfg)
	if err != nil {
		t.Fatalf("yamux client: %v", err)
	}
	defer clientSess.Close()

	// Push policy over control stream.
	ctrlStream, err := clientSess.Open()
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	if err := WriteFrame(ctrlStream, StreamHeader{Kind: StreamKindControl}); err != nil {
		t.Fatalf("write control header: %v", err)
	}
	if err := WriteFrame(ctrlStream, ControlMessage{
		Type:         ControlTypePolicy,
		Routes:       map[string]string{"prov-1": RouteModeDirect, "prov-2": RouteModeProxy},
		DefaultRoute: "prov-1",
	}); err != nil {
		t.Fatalf("write policy: %v", err)
	}

	// Wait briefly for policy to apply.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m, ok := uplink.RouteMode("prov-2"); ok && m == RouteModeProxy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m, ok := uplink.RouteMode("prov-1"); !ok || m != RouteModeDirect {
		t.Fatalf("prov-1 route mode: got %q ok=%v, want direct", m, ok)
	}
	if m, ok := uplink.RouteMode("prov-2"); !ok || m != RouteModeProxy {
		t.Fatalf("prov-2 route mode: got %q ok=%v, want proxy", m, ok)
	}

	// Emit egress_blocked event and read it on router control stream.
	uplink.EmitEvent(Event{Event: EventEgressBlocked, Host: "bad.example", Reason: "not_allowed"})
	var ev ControlMessage
	if err := ReadFrame(bufio.NewReader(ctrlStream), &ev); err != nil {
		t.Fatalf("read event: %v", err)
	}
	if ev.Type != ControlTypeEgressBlocked || ev.Host != "bad.example" || ev.Reason != "not_allowed" {
		t.Fatalf("unexpected event: %+v", ev)
	}

	// Open relay stream to echo server.
	relayStream, err := clientSess.Open()
	if err != nil {
		t.Fatalf("open relay: %v", err)
	}
	defer relayStream.Close()
	if err := WriteFrame(relayStream, StreamHeader{Kind: StreamKindRelay, Target: echoLn.Addr().String()}); err != nil {
		t.Fatalf("write relay header: %v", err)
	}
	var reply DialReply
	if err := ReadFrame(bufio.NewReader(relayStream), &reply); err != nil || !reply.OK {
		t.Fatalf("relay reply: %+v err=%v", reply, err)
	}
	_, _ = io.WriteString(relayStream, "hi")
	var out [2]byte
	if _, err := io.ReadFull(relayStream, out[:]); err != nil {
		t.Fatalf("relay read: %v", err)
	}
	if string(out[:]) != "hi" {
		t.Fatalf("got %q, want hi", string(out[:]))
	}
}

func TestUplinkServeCreatesParentDirectory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(t.TempDir(), "nested", "uplink.sock")
	uplink := NewUplinkServer(nil)
	errCh := make(chan error, 1)
	go func() {
		errCh <- uplink.Serve(ctx, sockPath)
	}()

	var conn net.Conn
	var err error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err = net.Dial("unix", sockPath)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial unix %s: %v", sockPath, err)
	}
	conn.Close()
	cancel()
	if serveErr := <-errCh; serveErr != nil {
		t.Fatalf("Serve: %v", serveErr)
	}
}
