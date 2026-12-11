package proxypool

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

// answeringProxy is an HTTP proxy that answers every request itself and
// counts them.
func answeringProxy(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(writer, body)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

// refusingProxy is a proxy address that closes every connection.
func refusingProxy(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	return "http://" + listener.Addr().String()
}

func parkedService(t *testing.T, entries []models.ProxyEntry) *Service {
	t.Helper()
	svc := setupRouterTestService(t)
	if _, err := svc.SaveCustomPool(context.Background(), &models.CustomProxyPool{ID: "team", Name: "Team", Entries: entries}); err != nil {
		t.Fatalf("SaveCustomPool: %v", err)
	}
	svc.SetProviderProxyLookup(func(context.Context, string) (models.ProviderProxyConfig, error) {
		return models.ProviderProxyConfig{Pool: "team"}, nil
	})
	return svc
}

func parkUntil(svc *Service, providerID, proxyURL string) (time.Time, bool) {
	parks := svc.ensureRouterState().parks
	parks.mu.Lock()
	defer parks.mu.Unlock()
	park, ok := parks.parks[parkKey{providerID: providerID, proxyURL: proxyURL}]
	return park.until, ok
}

func get(t *testing.T, transport http.RoundTripper) (string, error) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return string(body), nil
}

func TestParkedExitsServeAsLastResortSoonestFirst(t *testing.T) {
	late, lateHits := answeringProxy(t, "late")
	soon, soonHits := answeringProxy(t, "soon")
	refusing := refusingProxy(t)
	svc := parkedService(t, []models.ProxyEntry{{URL: late.URL}, {URL: soon.URL}, {URL: refusing}})
	svc.ParkExit("p", late.URL, 3*time.Minute)
	svc.ParkExit("p", soon.URL, 2*time.Minute)
	svc.ParkExit("p", refusing, time.Minute)
	svc.ParkExit("p", "http://127.0.0.1:1", 30*time.Second)
	refusingBefore, _ := parkUntil(svc, "p", refusing)

	body, err := get(t, svc.NewHTTPTransport(HTTPTransportOptions{ProviderID: "p"}))
	if err != nil || body != "soon" {
		t.Fatalf("got %q, %v; want the soonest-ending working exit", body, err)
	}
	if soonHits.Load() != 1 || lateHits.Load() != 0 {
		t.Fatalf("hits soon=%d late=%d", soonHits.Load(), lateHits.Load())
	}
	if _, parked := parkUntil(svc, "p", soon.URL); parked {
		t.Fatal("the exit that carried the request is still parked")
	}
	refusingAfter, parked := parkUntil(svc, "p", refusing)
	if !parked || !refusingAfter.After(refusingBefore) {
		t.Fatalf("failed last-resort exit: parked=%v until %v, before %v", parked, refusingAfter, refusingBefore)
	}
	if _, parked := parkUntil(svc, "p", late.URL); !parked {
		t.Fatal("an untried exit lost its park")
	}
	if _, parked := parkUntil(svc, "p", "http://127.0.0.1:1"); !parked {
		t.Fatal("an exit outside the pool lost its park")
	}
}

func TestRotatedExitStaysOutOfTheLastResort(t *testing.T) {
	first, firstHits := answeringProxy(t, "first")
	second, _ := answeringProxy(t, "second")
	svc := parkedService(t, []models.ProxyEntry{{URL: first.URL}, {URL: second.URL}})
	transport := svc.NewHTTPTransport(HTTPTransportOptions{ProviderID: "p"})
	svc.ParkExit("p", second.URL, 2*time.Minute)
	transport.AddAvoid(first.URL, time.Minute)

	body, err := get(t, transport)
	if err != nil || body != "second" || firstHits.Load() != 0 {
		t.Fatalf("got %q, %v, first hits %d; want the other parked exit", body, err, firstHits.Load())
	}
}

func TestUnparkedExitsComeBeforeParkedOnes(t *testing.T) {
	fresh, _ := answeringProxy(t, "fresh")
	parked, parkedHits := answeringProxy(t, "parked")
	svc := parkedService(t, []models.ProxyEntry{{URL: fresh.URL}, {URL: parked.URL}})
	svc.ParkExit("p", parked.URL, time.Minute)

	body, err := get(t, svc.NewHTTPTransport(HTTPTransportOptions{ProviderID: "p"}))
	if err != nil || body != "fresh" || parkedHits.Load() != 0 {
		t.Fatalf("got %q, %v, parked hits %d", body, err, parkedHits.Load())
	}
	if _, stillParked := parkUntil(svc, "p", parked.URL); !stillParked {
		t.Fatal("an untried parked exit lost its park")
	}
}

// scriptedBackend hands out fresh exits from a list, then nothing.
type scriptedBackend struct {
	fresh    []string
	disabled bool
}

func (b *scriptedBackend) Select(context.Context, proxypoollib.SelectRequest) (proxypoollib.SelectResult, error) {
	if b.disabled {
		return proxypoollib.SelectResult{Disabled: true}, nil
	}
	if len(b.fresh) == 0 {
		return proxypoollib.SelectResult{TimedOut: true}, nil
	}
	next := b.fresh[0]
	b.fresh = b.fresh[1:]
	return proxypoollib.SelectResult{Proxies: []proxypoollib.ProxyInfo{{URL: next}}}, nil
}
func (b *scriptedBackend) ReportFailure(string, proxypoollib.FailReason, bool) {}
func (b *scriptedBackend) ReportSuccess(string, time.Duration)                 {}

func selectAll(t *testing.T, backend proxypoollib.Backend, ctx context.Context, rounds int) []string {
	t.Helper()
	var picked []string
	for range rounds {
		result, err := backend.Select(ctx, proxypoollib.SelectRequest{})
		if err != nil {
			t.Fatalf("Select: %v", err)
		}
		if len(result.Proxies) == 0 {
			picked = append(picked, "")
			continue
		}
		picked = append(picked, result.Proxies[0].URL)
	}
	return picked
}

func TestLastResortFollowsFreshAttemptBudget(t *testing.T) {
	backend := &lastResortBackend{inner: &scriptedBackend{fresh: []string{"f1", "f2", "f3", "f4"}}}
	ctx := withLastResort(context.Background(), &lastResort{exits: []string{"p1", "p2"}})
	picked := selectAll(t, backend, ctx, 6)
	if !slices.Equal(picked, []string{"f1", "f2", "f3", "p1", "p2", ""}) {
		t.Fatalf("picked %v", picked)
	}
}

func TestLastResortKeepsTheBackendTimeout(t *testing.T) {
	backend := &lastResortBackend{inner: &scriptedBackend{}}
	fallback := &lastResort{exits: []string{"p1"}}
	ctx := withLastResort(context.Background(), fallback)
	if picked := selectAll(t, backend, ctx, 1); picked[0] != "p1" {
		t.Fatalf("picked %v", picked)
	}
	fallback.exhausted = false
	result, _ := backend.Select(ctx, proxypoollib.SelectRequest{})
	if !result.TimedOut || len(result.Proxies) != 0 {
		t.Fatalf("result %+v; want the backend timeout once no parked exit is left", result)
	}
}

func TestDisabledPoolNeverServesParkedExits(t *testing.T) {
	backend := &lastResortBackend{inner: &scriptedBackend{disabled: true}}
	ctx := withLastResort(context.Background(), &lastResort{exits: []string{"p1"}})
	result, _ := backend.Select(ctx, proxypoollib.SelectRequest{})
	if !result.Disabled || len(result.Proxies) != 0 {
		t.Fatalf("result %+v", result)
	}
}

// tunnelProxy is an HTTP CONNECT proxy that accepts every tunnel and holds
// it open. It counts the tunnels it accepted.
func tunnelProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	var tunnels atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buffer := make([]byte, 4096)
				read := 0
				for !strings.Contains(string(buffer[:read]), "\r\n\r\n") {
					n, err := conn.Read(buffer[read:])
					if err != nil {
						return
					}
					read += n
				}
				tunnels.Add(1)
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return "http://" + listener.Addr().String(), &tunnels
}

func TestDialRouteParksAndRecoversTheContainerExit(t *testing.T) {
	soon, soonTunnels := tunnelProxy(t)
	late, lateTunnels := tunnelProxy(t)
	svc := parkedService(t, []models.ProxyEntry{{URL: soon}, {URL: late}})
	svc.ParkExit("p", late, 2*time.Minute)
	svc.ParkExit("p", soon, time.Minute)
	allow := netguard.NewHostAllowList([]string{"example.com"})

	conn, exit, err := svc.DialRoute(context.Background(), "p", allow, "example.com:443")
	if err != nil || exit != soon || soonTunnels.Load() != 1 || lateTunnels.Load() != 0 {
		t.Fatalf("exit %q, err %v, tunnels soon=%d late=%d; want the soonest-ending park", exit, err, soonTunnels.Load(), lateTunnels.Load())
	}
	if _, parked := parkUntil(svc, "p", soon); parked {
		t.Fatal("the exit that carried the connection is still parked")
	}

	if !svc.ParkDockerExit("p", time.Hour) {
		t.Fatal("the exit of the latest connection was not parked")
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("the connection through the parked exit is still open")
	}

	_, exit, err = svc.DialRoute(context.Background(), "p", allow, "example.com:443")
	if err != nil || exit != late {
		t.Fatalf("exit %q, err %v; want the exit whose park ends first now", exit, err)
	}
}

func TestParkDockerExitClosesItsTunnels(t *testing.T) {
	svc := setupRouterTestService(t)
	if svc.ParkDockerExit("p", time.Minute) {
		t.Fatal("parked an exit before any tunnel opened")
	}
	local, remote := net.Pipe()
	defer remote.Close()
	tunnel := svc.trackTunnel("p", "http://203.0.113.7:8080", local)
	if !svc.ParkDockerExit("p", time.Minute) {
		t.Fatal("the exit of the latest tunnel was not parked")
	}
	if _, err := tunnel.Write([]byte("x")); err == nil {
		t.Fatal("the tunnel through the parked exit is still open")
	}
	if parked := svc.ParkedExits("p"); !slices.Equal(parked, []string{"http://203.0.113.7:8080"}) {
		t.Fatalf("parked %v", parked)
	}

	direct, other := net.Pipe()
	defer other.Close()
	defer direct.Close()
	svc.trackTunnel("p", "", direct)
	if svc.ParkDockerExit("p", time.Minute) {
		t.Fatal("parked an exit after a direct tunnel")
	}
}
