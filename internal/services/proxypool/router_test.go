package proxypool

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

func setupRouterTestService(t *testing.T) *Service {
	t.Helper()
	svc, err := New(testutil.SetupTestSQLite(t))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc
}

func TestRouterCustomPoolFailoverAndAvoid(t *testing.T) {
	ctx := context.Background()
	svc := setupRouterTestService(t)

	// Target HTTP server on loopback (allow-listed via wildcard, direct=false still blocks
	// loopback on Guard; so for this unit test we use a custom pool with Guard off by
	// testing customPoolBackend + NewHTTPTransport directly against a public-looking host or
	// by checking Guard behavior separately).
	var hits1, hits2 atomic.Int32
	proxy1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits1.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "via-p1")
	}))
	defer proxy1.Close()

	proxy2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits2.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "via-p2")
	}))
	defer proxy2.Close()

	// Dead proxy: immediately closes connection.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead: %v", err)
	}
	defer deadLn.Close()
	go func() {
		for {
			c, err := deadLn.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	deadURL := "http://" + deadLn.Addr().String()

	if _, err := svc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:   "team",
		Name: "Team",
		Entries: []models.ProxyEntry{
			{URL: deadURL, Country: "US"},
			{URL: proxy1.URL, Country: "US"},
			{URL: proxy2.URL, Country: "DE"},
		},
	}); err != nil {
		t.Fatalf("SaveCustomPool: %v", err)
	}

	svc.SetProviderProxyLookup(func(_ context.Context, providerID string) (models.ProviderProxyConfig, error) {
		if providerID == "p1" {
			return models.ProviderProxyConfig{Pool: "team", Countries: []string{"US"}}, nil
		}
		if providerID == "p2" {
			return models.ProviderProxyConfig{Pool: "team"}, nil
		}
		return models.ProviderProxyConfig{}, nil
	})

	// ResolvePolicy: p1 gets US, p2 gets all.
	pol1, poolName, err := svc.ResolvePolicy(ctx, "p1", ProxyRouteOverrides{})
	if err != nil || poolName != "team" || pol1.Direct || len(pol1.Countries) != 1 || pol1.Countries[0] != "US" {
		t.Fatalf("unexpected pol1: %+v pool=%q err=%v", pol1, poolName, err)
	}

	// IsProviderDirect
	direct, err := svc.IsProviderDirect(ctx, "p1")
	if err != nil || direct {
		t.Fatalf("expected p1 not direct, got %v err=%v", direct, err)
	}
	directEmpty, err := svc.IsProviderDirect(ctx, "other")
	if err != nil || !directEmpty {
		t.Fatalf("expected other direct, got %v err=%v", directEmpty, err)
	}

	// Test customPoolBackend failover: deadURL fails, proxy1 succeeds.
	rtr := svc.routerForPool("team")
	rt := rtr.Transport(func(*http.Request) (proxypoollib.RoutePolicy, error) {
		return proxypoollib.RoutePolicy{Countries: []string{"US"}, MaxAttempts: 3, DialTimeout: 2 * time.Second}, nil
	}, nil)
	// Use a dummy public host so netguard isn't needed; proxy1 answers directly.
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/hello", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "via-p1" || hits1.Load() != 1 {
		t.Fatalf("got %q hits1=%d, want via-p1", string(body), hits1.Load())
	}

	// ParkExit hides proxy1 from normal selection for p2.
	svc.ParkExit("p2", proxy1.URL, time.Minute)
	avoided := svc.ParkedExits("p2")
	if len(avoided) != 1 || avoided[0] != proxy1.URL {
		t.Fatalf("unexpected avoided: %v", avoided)
	}
}

func TestCustomPoolChangesDropRoutersAndCooldowns(t *testing.T) {
	ctx := context.Background()
	svc := setupRouterTestService(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "via-proxy")
	}))
	defer proxy.Close()
	pool := &models.CustomProxyPool{ID: "team", Name: "Team", Entries: []models.ProxyEntry{{URL: proxy.URL}}}
	if _, err := svc.SaveCustomPool(ctx, pool); err != nil {
		t.Fatalf("SaveCustomPool: %v", err)
	}
	byID := svc.routerForPool("team")
	svc.routerForPool("Team")
	(&customPoolBackend{service: svc, poolRef: "team"}).ReportFailure("http://192.0.2.1:8080", proxypoollib.FailTimeout, false)
	st := svc.ensureRouterState()

	if _, err := svc.SaveCustomPool(ctx, pool); err != nil {
		t.Fatalf("SaveCustomPool again: %v", err)
	}
	st.routersMu.Lock()
	routers := len(st.customRouters)
	st.routersMu.Unlock()
	st.cooldownMu.Lock()
	cooldowns := len(st.cooldowns)
	st.cooldownMu.Unlock()
	if routers != 0 || cooldowns != 0 {
		t.Fatalf("save kept %d routers and %d cooldowns, want none", routers, cooldowns)
	}
	if svc.routerForPool("team") == byID {
		t.Fatal("save must replace the router of the pool")
	}

	// A request that still holds the dropped router must keep working.
	rt := byID.Transport(func(*http.Request) (proxypoollib.RoutePolicy, error) {
		return proxypoollib.RoutePolicy{MaxAttempts: 1, DialTimeout: 2 * time.Second}, nil
	}, nil)
	request, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	response, err := rt.RoundTrip(request)
	if err != nil {
		t.Fatalf("dropped router RoundTrip: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if string(body) != "via-proxy" {
		t.Fatalf("got %q, want via-proxy", string(body))
	}

	if err := svc.DeleteCustomPool(ctx, "team"); err != nil {
		t.Fatalf("DeleteCustomPool: %v", err)
	}
	st.routersMu.Lock()
	routers = len(st.customRouters)
	st.routersMu.Unlock()
	if routers != 0 {
		t.Fatalf("delete kept %d routers, want none", routers)
	}
}

func TestCustomPoolCooldownsForgetEndedBackoffs(t *testing.T) {
	svc := setupRouterTestService(t)
	st := svc.ensureRouterState()
	now := time.Now()
	st.cooldownMu.Lock()
	st.cooldowns["http://192.0.2.1:8080"] = customCooldown{failures: 3, until: now.Add(-customCooldownMax - time.Minute)}
	st.cooldowns["http://192.0.2.2:8080"] = customCooldown{failures: 3, until: now.Add(-time.Second)}
	st.cooldownMu.Unlock()

	(&customPoolBackend{service: svc, poolRef: "team"}).ReportFailure("http://192.0.2.3:8080", proxypoollib.FailTimeout, false)

	st.cooldownMu.Lock()
	defer st.cooldownMu.Unlock()
	if _, ok := st.cooldowns["http://192.0.2.1:8080"]; ok {
		t.Fatal("entry whose backoff ended long ago must be forgotten")
	}
	if cd, ok := st.cooldowns["http://192.0.2.2:8080"]; !ok || cd.failures != 3 {
		t.Fatalf("entry whose backoff just ended must keep its failure count: %+v/%v", cd, ok)
	}
	if _, ok := st.cooldowns["http://192.0.2.3:8080"]; !ok {
		t.Fatal("reported failure must start a cooldown")
	}
}

func TestDialRouteBlocksDisallowedHost(t *testing.T) {
	ctx := context.Background()
	svc := setupRouterTestService(t)
	allow := netguard.NewHostAllowList([]string{"api.example.com"})

	_, _, err := svc.DialRoute(ctx, "", allow, "evil.example.org:443")
	if !errors.Is(err, proxypoollib.ErrTargetBlocked) {
		t.Fatalf("got %v, want ErrTargetBlocked", err)
	}
}

func TestResolvePolicyCountryPrecedence(t *testing.T) {
	ctx := context.Background()
	svc := setupRouterTestService(t)
	if _, err := svc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "team",
		Name:    "Team",
		Entries: []models.ProxyEntry{{URL: "http://127.0.0.1:8888", Country: "DE"}},
	}); err != nil {
		t.Fatalf("SaveCustomPool: %v", err)
	}
	svc.SetProviderProxyLookup(func(_ context.Context, providerID string) (models.ProviderProxyConfig, error) {
		if providerID == "with-countries" {
			return models.ProviderProxyConfig{Pool: "team", Countries: []string{"DE", "NL"}}, nil
		}
		return models.ProviderProxyConfig{Pool: "team"}, nil
	})

	pol, _, err := svc.ResolvePolicy(ctx, "no-countries", ProxyRouteOverrides{DefaultCountries: []string{"US", "CA"}})
	if err != nil {
		t.Fatalf("ResolvePolicy default_countries: %v", err)
	}
	if len(pol.Countries) != 2 || pol.Countries[0] != "US" || pol.Countries[1] != "CA" {
		t.Fatalf("got %v, want [US CA]", pol.Countries)
	}

	pol, _, err = svc.ResolvePolicy(ctx, "with-countries", ProxyRouteOverrides{DefaultCountries: []string{"US", "CA"}})
	if err != nil {
		t.Fatalf("ResolvePolicy operator override: %v", err)
	}
	if len(pol.Countries) != 2 || pol.Countries[0] != "DE" || pol.Countries[1] != "NL" {
		t.Fatalf("got %v, want [DE NL]", pol.Countries)
	}

	pol, _, err = svc.ResolvePolicy(ctx, "with-countries", ProxyRouteOverrides{
		DefaultCountries: []string{"US"},
		Countries:        []string{"JP"},
	})
	if err != nil {
		t.Fatalf("ResolvePolicy per-client override: %v", err)
	}
	if len(pol.Countries) != 1 || pol.Countries[0] != "JP" {
		t.Fatalf("got %v, want [JP]", pol.Countries)
	}
}

func TestAllowAutoPoolRejectionInResolvePolicyIsDirectAndDialRoute(t *testing.T) {
	ctx := context.Background()
	svc := setupRouterTestService(t)

	if _, err := svc.SaveCustomPool(ctx, &models.CustomProxyPool{
		ID:      "team",
		Name:    "Team",
		Entries: []models.ProxyEntry{{URL: "http://127.0.0.1:8888", Country: "US"}},
	}); err != nil {
		t.Fatalf("SaveCustomPool: %v", err)
	}
	poolOff := false
	if err := svc.ApplyConfiguration(models.RouterConfiguration{ProxyPoolEnabled: &poolOff}); err != nil {
		t.Fatalf("ApplyConfiguration: %v", err)
	}

	svc.SetProviderProxyLookup(func(_ context.Context, providerID string) (models.ProviderProxyConfig, error) {
		switch providerID {
		case "auto-upper":
			return models.ProviderProxyConfig{Pool: "AUTO", Fallback: "direct"}, nil
		case "custom":
			return models.ProviderProxyConfig{Pool: "team"}, nil
		default:
			return models.ProviderProxyConfig{}, nil
		}
	})

	disallow := false
	svc.SetProviderHintsLookup(func(_ context.Context, providerID string) (models.ProviderProxyHints, error) {
		if providerID == "auto-upper" || providerID == "custom" {
			return models.ProviderProxyHints{AllowAutoPool: &disallow}, nil
		}
		return models.ProviderProxyHints{}, nil
	})

	if _, _, err := svc.ResolvePolicy(ctx, "auto-upper", ProxyRouteOverrides{}); !errors.Is(err, apierrors.ErrAutoProxyPoolRejected) {
		t.Fatalf("ResolvePolicy(auto-upper): got %v, want ErrAutoProxyPoolRejected", err)
	}
	if _, _, err := svc.ResolvePolicy(ctx, "direct", ProxyRouteOverrides{
		ExplicitConfig: &models.ProviderProxyConfig{Pool: "auto", Fallback: "direct"},
		AllowAutoPool:  &disallow,
	}); !errors.Is(err, apierrors.ErrAutoProxyPoolRejected) {
		t.Fatalf("ResolvePolicy(override AllowAutoPool=false): got %v, want ErrAutoProxyPoolRejected", err)
	}
	if _, _, err := svc.ResolvePolicy(ctx, "custom", ProxyRouteOverrides{}); err != nil {
		t.Fatalf("ResolvePolicy(custom): unexpected error %v", err)
	}
	if pol, _, err := svc.ResolvePolicy(ctx, "direct", ProxyRouteOverrides{}); err != nil || !pol.Direct {
		t.Fatalf("ResolvePolicy(direct): pol=%+v err=%v", pol, err)
	}

	isDirect, err := svc.IsProviderDirect(ctx, "auto-upper")
	if err != nil {
		t.Fatalf("IsProviderDirect(auto-upper): %v", err)
	}
	if isDirect {
		t.Fatal("IsProviderDirect(auto-upper) must be false when auto pool is rejected")
	}

	allow := netguard.NewHostAllowList([]string{"example.com"})
	if _, _, err := svc.DialRoute(ctx, "auto-upper", allow, "example.com:443"); !errors.Is(err, apierrors.ErrAutoProxyPoolRejected) {
		t.Fatalf("DialRoute(auto-upper): got %v, want ErrAutoProxyPoolRejected", err)
	}
}
