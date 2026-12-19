package dockerengine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPIEscapesSingleSegmentIDs(t *testing.T) {
	var seenRawPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRawPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	connector, err := NewConnector(Options{Endpoint: Endpoint{Kind: EndpointTCP, Address: server.Listener.Addr().String()}})
	if err != nil {
		t.Fatalf("NewConnector: %v", err)
	}
	client := NewClient(connector)
	defer client.Close()

	if _, err := client.ContainerInspect(context.Background(), "../version"); err != nil {
		t.Fatalf("ContainerInspect: %v", err)
	}
	if seenRawPath != "/v"+APIVersion+"/containers/..%2Fversion/json" {
		t.Fatalf("expected escaped container ID path, got %q", seenRawPath)
	}

	if err := client.VolumeRemove(context.Background(), "vol/with?chars"); err != nil {
		t.Fatalf("VolumeRemove: %v", err)
	}
	if seenRawPath != "/v"+APIVersion+"/volumes/vol%2Fwith%3Fchars" {
		t.Fatalf("expected escaped volume name path, got %q", seenRawPath)
	}

	for _, bad := range []string{"", ".", ".."} {
		if _, err := client.ContainerInspect(context.Background(), bad); err == nil {
			t.Fatalf("expected ContainerInspect(%q) to fail", bad)
		}
		if err := client.VolumeRemove(context.Background(), bad); err == nil {
			t.Fatalf("expected VolumeRemove(%q) to fail", bad)
		}
	}
}
