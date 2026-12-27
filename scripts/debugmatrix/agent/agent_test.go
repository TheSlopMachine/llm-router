package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestAgentAuthAndRPCAndReverseProxy(t *testing.T) {
	const secret = "test-secret-123"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Pick free ports.
	controlProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	controlPort := controlProbe.Addr().(*net.TCPAddr).Port
	controlProbe.Close()

	proxyProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyPort := proxyProbe.Addr().(*net.TCPAddr).Port
	proxyProbe.Close()

	// Mock upstream on the host side.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-From", "host-proxy")
		_, _ = io.WriteString(w, "hello-from-host:"+r.URL.Path)
	}))
	defer upstream.Close()
	upstreamAddr := strings.TrimPrefix(upstream.URL, "http://")

	go func() {
		_ = runServe(ctx, controlPort, proxyPort, secret)
	}()

	// Wait for agent listener.
	var badConn net.Conn
	for range 50 {
		badConn, err = net.DialTimeout("tcp", controlAddr(controlPort), 200*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("agent did not start: %v", err)
	}
	// Wrong secret must be rejected.
	_, _ = io.WriteString(badConn, "AUTH wrong\n")
	line, err := bufio.NewReader(badConn).ReadString('\n')
	badConn.Close()
	if err != nil || !strings.HasPrefix(line, "ERR ") {
		t.Fatalf("expected ERR unauthorized, got %q (err=%v)", line, err)
	}

	// Valid handshake upgrades to yamux.
	conn, err := net.Dial("tcp", controlAddr(controlPort))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "AUTH "+secret+"\n")
	reader := bufio.NewReader(conn)
	line, err = reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "OK" {
		t.Fatalf("expected OK, got %q (err=%v)", line, err)
	}

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	session, err := yamux.Client(&bufferedConn{Conn: conn, reader: reader}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// Accept reverse-tunnel streams from the agent and forward to upstream.
	go func() {
		for {
			stream, err := session.Accept()
			if err != nil {
				return
			}
			go func(s net.Conn) {
				defer s.Close()
				dst, err := net.Dial("tcp", upstreamAddr)
				if err != nil {
					return
				}
				defer dst.Close()
				pipe(s, dst)
			}(stream)
		}
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				return session.Open()
			},
		},
	}

	// Health check.
	resp, err := client.Get("http://agent/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}

	// Put, Get, List files.
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "nested", "test.txt")
	putReq, _ := http.NewRequest(http.MethodPut, "http://agent/files?path="+url.QueryEscape(filePath), strings.NewReader("alpha-beta"))
	resp, err = client.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put file status = %d", resp.StatusCode)
	}

	resp, err = client.Get("http://agent/files?path=" + url.QueryEscape(filePath))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "alpha-beta" {
		t.Fatalf("get file = %q, want alpha-beta", got)
	}

	// Exec normal command + proxy reachability.
	var argv []string
	if runtime.GOOS == "windows" {
		argv = []string{"cmd", "/c", "echo hi"}
	} else {
		argv = []string{"sh", "-c", "echo hi"}
	}
	payload, _ := json.Marshal(execRequest{Arguments: argv, Directory: tempDir, TimeoutMS: 5000})
	resp, err = client.Post("http://agent/exec", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	var execOut execResponse
	_ = json.NewDecoder(resp.Body).Decode(&execOut)
	resp.Body.Close()
	if execOut.ExitCode != 0 || !strings.Contains(execOut.Stdout, "hi") {
		t.Fatalf("unexpected exec response: %+v", execOut)
	}

	// Reverse proxy request from inside the "container" reaches the host mock server.
	proxyResp, err := http.Get("http://" + controlAddr(proxyPort) + "/v1/ping")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(proxyResp.Body)
	proxyResp.Body.Close()
	if string(body) != "hello-from-host:/v1/ping" || proxyResp.Header.Get("X-From") != "host-proxy" {
		t.Fatalf("reverse proxy got %q header=%q", body, proxyResp.Header.Get("X-From"))
	}
}

func controlAddr(port int) string {
	return net.JoinHostPort("127.0.0.1", itoa(port))
}

func itoa(value int) string {
	return string(bytes.TrimSpace(jsonNumber(value)))
}

func jsonNumber(value int) []byte {
	raw, _ := json.Marshal(value)
	return raw
}
