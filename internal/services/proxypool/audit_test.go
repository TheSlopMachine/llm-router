package proxypool

import (
	"fmt"
	"testing"
	"time"

	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

func TestParkExitPrunesExpiredEntries(t *testing.T) {
	service := &Service{}
	for i := 0; i < 50; i++ {
		service.ParkExit(fmt.Sprintf("provider-%d", i), "http://1.2.3.4:8080", time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	service.ParkExit("active-provider", "http://5.6.7.8:8080", time.Minute)

	parks := service.ensureRouterState().parks
	parks.mu.Lock()
	count := len(parks.parks)
	parks.mu.Unlock()
	if count != 1 {
		t.Fatalf("expected 1 live park after pruning expired entries, got %d", count)
	}
}

func TestRouterHTTPTransportCapsLocalAvoid(t *testing.T) {
	service := &Service{}
	transport := service.NewHTTPTransport(HTTPTransportOptions{})
	for i := 0; i < maxLocalAvoid+50; i++ {
		transport.AddAvoid(fmt.Sprintf("http://1.2.3.%d:%d", i%250, 8000+i), 0)
	}
	avoids := transport.localAvoids()
	if len(avoids) != maxLocalAvoid {
		t.Fatalf("expected localAvoid capped at %d, got %d", maxLocalAvoid, len(avoids))
	}
	newest := fmt.Sprintf("http://1.2.3.%d:%d", (maxLocalAvoid+49)%250, 8000+maxLocalAvoid+49)
	if avoids[len(avoids)-1] != newest {
		t.Fatalf("expected newest entry %q retained, got %q", newest, avoids[len(avoids)-1])
	}
}

func TestRouterReusesSharedRoundTripperPerPool(t *testing.T) {
	service := &Service{}
	st := service.ensureRouterState()
	rtr := service.routerForPool("")
	first := service.sharedRoundTripper(rtr)
	second := service.sharedRoundTripper(rtr)
	if first == nil || second == nil {
		t.Fatal("expected non-nil round tripper")
	}
	if first != second {
		t.Fatal("expected sharedRoundTripper to reuse the same RoundTripper per router")
	}
	service.CloseRouter()
	st.routersMu.Lock()
	remaining := len(st.roundTrippers)
	st.routersMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected CloseRouter to clear roundTrippers, got %d", remaining)
	}
}

func TestCloneMetadataReturnsNilForEmptyMap(t *testing.T) {
	if got := cloneMetadata(map[string]string{}); got != nil {
		t.Fatalf("expected nil for empty metadata map, got %#v", got)
	}
	cloned := cloneMetadata(map[string]string{"country": "US"})
	if cloned["country"] != "US" {
		t.Fatalf("expected metadata value preserved, got %#v", cloned)
	}
	_ = proxypoollib.ProxyState{}
}
