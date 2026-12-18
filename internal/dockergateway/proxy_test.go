package dockergateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func authorization(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(ProxyUser+":"+token))
}

func runConnectionRequest(t *testing.T, proxy *Proxy, rawRequest string) *http.Response {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() { _ = clientSide.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	done := make(chan struct{})
	go func() {
		defer close(done)
		proxy.handleConnection(ctx, serverSide)
	}()

	if _, err := io.WriteString(clientSide, rawRequest); err != nil {
		t.Fatalf("write request: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(clientSide), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return response
}

func startLoopbackProxy(t *testing.T, proxy *Proxy) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	// Use Serve directly through a dynamically chosen address; reserve via ctx shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- proxy.Serve(ctx, address)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		connection, dialError := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if dialError == nil {
			_ = connection.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("proxy failed to start on %s: %v", address, dialError)
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Cleanup(func() {
		cancel()
		if err := <-serveErrors; err != nil {
			t.Errorf("Serve returned error: %v", err)
		}
	})
	return address
}

func TestProxyRequiresCredentials(t *testing.T) {
	proxy := NewProxy([]string{"api.example.com"}, "secret", &bytes.Buffer{})
	for _, header := range []string{"", authorization("wrong"), "Bearer secret"} {
		authLine := ""
		if header != "" {
			authLine = "Proxy-Authorization: " + header + "\r\n"
		}
		raw := "GET http://api.example.com/ HTTP/1.1\r\nHost: api.example.com\r\n" + authLine + "\r\n"
		response := runConnectionRequest(t, proxy, raw)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("header %q: status %d, want 407", header, response.StatusCode)
		}
	}
}

func TestProxyBlocksOutsideAllowList(t *testing.T) {
	output := &bytes.Buffer{}
	proxy := NewProxy([]string{"api.example.com"}, "secret", output)
	cases := map[string]string{
		"other.example.com:443": "not_allowed",
		"10.0.0.5:443":          "not_public",
	}
	for target, reason := range cases {
		output.Reset()
		raw := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", target, target, authorization("secret"))
		response := runConnectionRequest(t, proxy, raw)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("CONNECT %s: status %d, want 403", target, response.StatusCode)
		}
		var event Event
		if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
			t.Fatalf("CONNECT %s: event line %q: %v", target, output.String(), err)
		}
		host, _, _ := net.SplitHostPort(target)
		if event.Event != EventEgressBlocked || event.Host != host || event.Reason != reason {
			t.Errorf("CONNECT %s: event %+v, want %s for %s", target, event, reason, host)
		}
	}
}

func TestProxyRefusesPrivateAnswersUnderWildcard(t *testing.T) {
	output := &bytes.Buffer{}
	proxy := NewProxy([]string{"*"}, "secret", output)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := proxy.dialAllowed(ctx, "tcp", "127.0.0.1:80"); err == nil {
		t.Fatal("dial to loopback under wildcard succeeded")
	}
	if _, err := proxy.dialAllowed(ctx, "tcp", "localhost:80"); err == nil {
		t.Fatal("dial to localhost under wildcard succeeded")
	}
	if !strings.Contains(output.String(), `"reason":"not_public"`) {
		t.Errorf("events %q lack not_public", output.String())
	}
}

func TestProxyConnectTunnelAndPipelinedBytes(t *testing.T) {
	upstreamListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upstreamListener.Close()

	go func() {
		connection, acceptError := upstreamListener.Accept()
		if acceptError != nil {
			return
		}
		defer connection.Close()
		buffer := make([]byte, 5)
		if _, err := io.ReadFull(connection, buffer); err != nil {
			return
		}
		_, _ = connection.Write([]byte("echo:" + string(buffer)))
	}()

	proxy := NewProxy([]string{"*"}, "secret", &bytes.Buffer{})
	proxy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
	}

	proxyAddress := startLoopbackProxy(t, proxy)
	connection, err := net.DialTimeout("tcp", proxyAddress, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer connection.Close()

	target := upstreamListener.Addr().String()
	// Pipeline the first tunnel payload right after the CONNECT headers.
	raw := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\nhello", target, target, authorization("secret"))
	if _, err := io.WriteString(connection, raw); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}

	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", response.StatusCode)
	}

	reply, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read tunnel reply: %v", err)
	}
	if string(reply) != "echo:hello" {
		t.Fatalf("tunnel reply = %q, want %q", string(reply), "echo:hello")
	}
}

func TestProxyHTTPForwarding(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("Proxy-Authorization leaked to upstream: %q", request.Header.Get("Proxy-Authorization"))
		}
		if request.Header.Get("X-Proxy-Only") != "" {
			t.Errorf("Connection-nominated hop header leaked to upstream: %q", request.Header.Get("X-Proxy-Only"))
		}
		if request.Header.Get("X-Custom") != "kept" {
			t.Errorf("X-Custom = %q, want kept", request.Header.Get("X-Custom"))
		}

		switch request.URL.Path {
		case "/get":
			writer.Header().Set("X-Upstream", "ok")
			_, _ = io.WriteString(writer, "hello get")
		case "/post":
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Errorf("read POST body: %v", err)
			}
			_, _ = io.WriteString(writer, "posted:"+string(body))
		case "/chunked":
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Errorf("read chunked body: %v", err)
			}
			flusher := writer.(http.Flusher)
			writer.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(writer, "chunk1:"+string(body))
			flusher.Flush()
			_, _ = io.WriteString(writer, ":chunk2")
			flusher.Flush()
		case "/head":
			writer.Header().Set("Content-Length", "9")
			writer.WriteHeader(http.StatusOK)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer upstream.Close()

	proxy := NewProxy([]string{"*"}, "secret", &bytes.Buffer{})
	proxy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
	}
	proxyAddress := startLoopbackProxy(t, proxy)

	proxyURL, _ := url.Parse("http://" + ProxyUser + ":secret@" + proxyAddress)
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}

	// GET + hop header stripping.
	getRequest, _ := http.NewRequest(http.MethodGet, upstream.URL+"/get", nil)
	getRequest.Header.Set("X-Custom", "kept")
	getRequest.Header.Set("X-Proxy-Only", "drop-me")
	getRequest.Header.Add("Connection", "X-Proxy-Only")
	getResponse, err := client.Do(getRequest)
	if err != nil {
		t.Fatalf("GET through proxy: %v", err)
	}
	getBody, _ := io.ReadAll(getResponse.Body)
	_ = getResponse.Body.Close()
	if getResponse.StatusCode != http.StatusOK || string(getBody) != "hello get" || getResponse.Header.Get("X-Upstream") != "ok" {
		t.Fatalf("GET got status=%d body=%q upstreamHeader=%q", getResponse.StatusCode, getBody, getResponse.Header.Get("X-Upstream"))
	}

	// POST with Content-Length.
	postRequest, _ := http.NewRequest(http.MethodPost, upstream.URL+"/post", strings.NewReader("payload-123"))
	postRequest.Header.Set("X-Custom", "kept")
	postResponse, err := client.Do(postRequest)
	if err != nil {
		t.Fatalf("POST through proxy: %v", err)
	}
	postBody, _ := io.ReadAll(postResponse.Body)
	_ = postResponse.Body.Close()
	if string(postBody) != "posted:payload-123" {
		t.Fatalf("POST got %q", postBody)
	}

	// Chunked request + chunked response (ContentLength == -1 forces chunked encoding).
	chunkedRequest, _ := http.NewRequest(http.MethodPost, upstream.URL+"/chunked", io.NopCloser(strings.NewReader("stream-body")))
	chunkedRequest.ContentLength = -1
	chunkedRequest.Header.Set("X-Custom", "kept")
	chunkedResponse, err := client.Do(chunkedRequest)
	if err != nil {
		t.Fatalf("chunked POST through proxy: %v", err)
	}
	chunkedBody, _ := io.ReadAll(chunkedResponse.Body)
	_ = chunkedResponse.Body.Close()
	if string(chunkedBody) != "chunk1:stream-body:chunk2" {
		t.Fatalf("chunked got %q", chunkedBody)
	}

	// HEAD response has Content-Length header but zero body bytes.
	headRequest, _ := http.NewRequest(http.MethodHead, upstream.URL+"/head", nil)
	headRequest.Header.Set("X-Custom", "kept")
	headResponse, err := client.Do(headRequest)
	if err != nil {
		t.Fatalf("HEAD through proxy: %v", err)
	}
	headBody, _ := io.ReadAll(headResponse.Body)
	_ = headResponse.Body.Close()
	if headResponse.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD got status=%d body=%q", headResponse.StatusCode, headBody)
	}

	// Non-http scheme rejection.
	rawFTP := fmt.Sprintf("GET ftp://api.example.com/file HTTP/1.1\r\nHost: api.example.com\r\nProxy-Authorization: %s\r\n\r\n", authorization("secret"))
	ftpResponse := runConnectionRequest(t, proxy, rawFTP)
	_ = ftpResponse.Body.Close()
	if ftpResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-http scheme status = %d, want 400", ftpResponse.StatusCode)
	}
}

func TestProxyEventJSONEscaping(t *testing.T) {
	output := &bytes.Buffer{}
	proxy := NewProxy([]string{"api.example.com"}, "secret", output)
	tricky := Event{
		Event:  EventEgressBlocked,
		Host:   "bad\"host\\path\nline\x01",
		Reason: "not_allowed\tdetail\r\x1f",
	}
	proxy.emit(tricky)

	var decoded Event
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &decoded); err != nil {
		t.Fatalf("json.Unmarshal(%q): %v", output.String(), err)
	}
	if decoded != tricky {
		t.Fatalf("decoded %+v, want %+v", decoded, tricky)
	}
}

func TestRelayBridgesOnePort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buffer := make([]byte, 4)
		_, _ = conn.Read(buffer)
		_, _ = conn.Write([]byte("pong:" + string(buffer)))
	}()
	output := &bytes.Buffer{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := Relay(ctx, listener.Addr().String(), strings.NewReader("ping"), output); err != nil {
		t.Fatalf("Relay error = %v", err)
	}
	if output.String() != "pong:ping" {
		t.Fatalf("Relay output = %q", output.String())
	}
}

// deadlineConn records whether a handler set a read deadline before its
// first read.
type deadlineConn struct {
	net.Conn
	mu             sync.Mutex
	deadlineFirst  bool
	readOrDeadline bool
}

func (conn *deadlineConn) SetReadDeadline(deadline time.Time) error {
	conn.mu.Lock()
	if !conn.readOrDeadline {
		conn.readOrDeadline = true
		conn.deadlineFirst = !deadline.IsZero()
	}
	conn.mu.Unlock()
	return conn.Conn.SetReadDeadline(deadline)
}

func (conn *deadlineConn) Read(buffer []byte) (int, error) {
	conn.mu.Lock()
	conn.readOrDeadline = true
	conn.mu.Unlock()
	return conn.Conn.Read(buffer)
}

// assertHandshakeDeadline runs a handler on one side of a pipe whose peer
// closes without a word, and fails unless the handler set a read deadline
// before it read.
func assertHandshakeDeadline(t *testing.T, handle func(net.Conn)) {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	recorded := &deadlineConn{Conn: serverSide}
	done := make(chan struct{})
	go func() {
		defer close(done)
		handle(recorded)
	}()
	_ = clientSide.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after the peer closed")
	}
	recorded.mu.Lock()
	defer recorded.mu.Unlock()
	if !recorded.deadlineFirst {
		t.Fatal("handler read before it set a read deadline")
	}
}

func TestTunnelHandshakeHasReadDeadline(t *testing.T) {
	proxy := NewProxy(nil, "token", io.Discard)
	assertHandshakeDeadline(t, func(conn net.Conn) { proxy.handleTunnelConn(context.Background(), conn) })
}

func TestTCPDNSQueryHasReadDeadline(t *testing.T) {
	server := NewDNSServer(nil, NewFakeIPPool(), "", nil, nil)
	assertHandshakeDeadline(t, func(conn net.Conn) { server.serveTCPQuery(context.Background(), conn) })
}
