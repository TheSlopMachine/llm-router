package luaplugin

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Every http_client call builds its own transport. A kept-alive connection
// left in it would stay open after the execution, so the execution end must
// close it.
func TestExecutionEndClosesIdleHTTPConnections(t *testing.T) {
	closed := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()

	ctx := &executionContext{pluginID: "idle-test"}
	client := newPluginHTTPClient(ctx, 5000, httpClientProxyOptions{})
	// The guard admits public addresses only; dial the test server instead.
	client.directTransport.DialContext = func(dialContext context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(dialContext, network, server.Listener.Addr().String())
	}
	response, err := client.client.Get("http://provider.example/")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	response.Body.Close()

	select {
	case <-closed:
		t.Fatal("connection closed before the execution ended")
	case <-time.After(100 * time.Millisecond):
	}
	ctx.closeHTTPClients()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("idle connection stays open after the execution ended")
	}
}
