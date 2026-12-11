package proxypool

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

// ProxyRouteOverrides tunes route resolution for one client or call.
type ProxyRouteOverrides struct {
	ForceDirect         bool
	ExplicitConfig      *models.ProviderProxyConfig
	DefaultCountries    []string
	Countries           []string
	Fallback            string
	AllowDirectFallback *bool
	StickyKey           string
	StickyTTL           time.Duration
	Avoid               []string
	AllowList           netguard.HostAllowList
	HasAllowList        bool
	IPv4Only            bool
	DialTimeout         time.Duration
}

// HTTPTransportOptions configures a port-less HTTP RoundTripper bound to
// the proxy router for one provider/plugin client.
type HTTPTransportOptions struct {
	ProviderID      string
	PluginID        string
	TypeKey         string
	DirectTransport http.RoundTripper
	Overrides       ProxyRouteOverrides
	// OnResolved is called when a request completes or fails with the proxy URL
	// used ("" for direct), allowing the caller to track the last exit for
	// rotate_proxy without exposing the URL to untrusted code.
	OnResolved func(proxyURL string)
}

type avoidKey struct {
	providerID string
	proxyURL   string
}

type customCooldown struct {
	failures int
	until    time.Time
}

type routerState struct {
	providerLookup func(ctx context.Context, providerID string) (models.ProviderProxyConfig, error)

	policyMu    sync.RWMutex
	policyCache map[string]models.ProviderProxyConfig

	customPoolsMu sync.RWMutex
	customPools   map[string]*models.CustomProxyPool

	routersMu     sync.Mutex
	autoRouter    *proxypoollib.ProxyRouter
	directRouter  *proxypoollib.ProxyRouter
	disabledRtr   *proxypoollib.ProxyRouter
	customRouters map[string]*proxypoollib.ProxyRouter

	cooldownMu sync.Mutex
	cooldowns  map[string]customCooldown
	rrCounter  atomic.Uint64

	avoidMu sync.Mutex
	avoids  map[avoidKey]time.Time
}

func (s *Service) initRouterState() {
	if s.router != nil {
		return
	}
	s.router = &routerState{
		policyCache:   make(map[string]models.ProviderProxyConfig),
		customPools:   make(map[string]*models.CustomProxyPool),
		customRouters: make(map[string]*proxypoollib.ProxyRouter),
		cooldowns:     make(map[string]customCooldown),
		avoids:        make(map[avoidKey]time.Time),
	}
}

func (s *Service) ensureRouterState() *routerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initRouterState()
	return s.router
}

// SetProviderProxyLookup wires the callback used to read a provider's proxy
// preferences when not cached.
func (s *Service) SetProviderProxyLookup(fn func(ctx context.Context, providerID string) (models.ProviderProxyConfig, error)) {
	st := s.ensureRouterState()
	st.policyMu.Lock()
	st.providerLookup = fn
	st.policyMu.Unlock()
}

// InvalidateProviderPolicy drops the cached proxy policy for providerID.
func (s *Service) InvalidateProviderPolicy(providerID string) {
	if s == nil || s.router == nil {
		return
	}
	s.router.policyMu.Lock()
	if providerID == "" {
		s.router.policyCache = make(map[string]models.ProviderProxyConfig)
	} else {
		delete(s.router.policyCache, providerID)
	}
	s.router.policyMu.Unlock()
}

func (s *Service) invalidateCustomPools() {
	if s == nil || s.router == nil {
		return
	}
	s.router.customPoolsMu.Lock()
	s.router.customPools = make(map[string]*models.CustomProxyPool)
	s.router.customPoolsMu.Unlock()
}

// CloseRouter closes idle HTTP transports held by the proxy router.
func (s *Service) CloseRouter() {
	if s == nil || s.router == nil {
		return
	}
	st := s.router
	st.routersMu.Lock()
	if st.autoRouter != nil {
		st.autoRouter.Close()
	}
	if st.directRouter != nil {
		st.directRouter.Close()
	}
	if st.disabledRtr != nil {
		st.disabledRtr.Close()
	}
	for _, r := range st.customRouters {
		r.Close()
	}
	st.customRouters = make(map[string]*proxypoollib.ProxyRouter)
	st.routersMu.Unlock()
}

// AvoidExit temporarily avoids proxyURL for providerID (e.g. after upstream
// 403/429) without marking it dead for other providers.
func (s *Service) AvoidExit(providerID, proxyURL string, ttl time.Duration) {
	if s == nil || providerID == "" || proxyURL == "" || ttl <= 0 {
		return
	}
	st := s.ensureRouterState()
	st.avoidMu.Lock()
	st.avoids[avoidKey{providerID: providerID, proxyURL: proxyURL}] = time.Now().Add(ttl)
	st.avoidMu.Unlock()
}

// AvoidedExits returns active avoided proxy URLs for providerID.
func (s *Service) AvoidedExits(providerID string) []string {
	if s == nil || s.router == nil || providerID == "" {
		return nil
	}
	st := s.router
	now := time.Now()
	st.avoidMu.Lock()
	defer st.avoidMu.Unlock()
	var out []string
	for k, until := range st.avoids {
		if !until.After(now) {
			delete(st.avoids, k)
			continue
		}
		if k.providerID == providerID {
			out = append(out, k.proxyURL)
		}
	}
	return out
}

func (s *Service) providerProxyConfig(ctx context.Context, providerID string) (models.ProviderProxyConfig, error) {
	if providerID == "" {
		return models.ProviderProxyConfig{}, nil
	}
	st := s.ensureRouterState()
	st.policyMu.RLock()
	cached, ok := st.policyCache[providerID]
	lookup := st.providerLookup
	st.policyMu.RUnlock()
	if ok {
		return cached, nil
	}
	if lookup == nil {
		return models.ProviderProxyConfig{}, nil
	}
	cfg, err := lookup(ctx, providerID)
	if err != nil {
		return models.ProviderProxyConfig{}, err
	}
	st.policyMu.Lock()
	st.policyCache[providerID] = cfg
	st.policyMu.Unlock()
	return cfg, nil
}

// IsProviderDirect reports whether providerID is currently configured to route
// directly without a proxy pool.
func (s *Service) IsProviderDirect(ctx context.Context, providerID string) (bool, error) {
	if s == nil {
		return true, nil
	}
	cfg, err := s.providerProxyConfig(ctx, providerID)
	if err != nil {
		return false, err
	}
	if cfg.Pool == "" {
		return true, nil
	}
	if !s.poolAvailable(cfg.Pool) && cfg.Fallback == string(proxypoollib.FallbackDirect) {
		return true, nil
	}
	return false, nil
}

func (s *Service) findCustomPoolCached(ctx context.Context, poolRef string) (*models.CustomProxyPool, error) {
	st := s.ensureRouterState()
	key := strings.ToLower(strings.TrimSpace(poolRef))
	st.customPoolsMu.RLock()
	cached, ok := st.customPools[key]
	st.customPoolsMu.RUnlock()
	if ok {
		return cached, nil
	}
	pool, err := s.findCustomPool(ctx, poolRef)
	if err != nil {
		return nil, err
	}
	st.customPoolsMu.Lock()
	st.customPools[key] = pool
	st.customPools[strings.ToLower(pool.ID)] = pool
	st.customPoolsMu.Unlock()
	return pool, nil
}

type disabledBackend struct{}

func (disabledBackend) Select(context.Context, proxypoollib.SelectRequest) (proxypoollib.SelectResult, error) {
	return proxypoollib.SelectResult{Disabled: true}, nil
}
func (disabledBackend) ReportFailure(string, proxypoollib.FailReason, bool) {}
func (disabledBackend) ReportSuccess(string, time.Duration)                 {}

type customPoolBackend struct {
	service *Service
	poolRef string
}

func (b *customPoolBackend) Select(ctx context.Context, req proxypoollib.SelectRequest) (proxypoollib.SelectResult, error) {
	pool, err := b.service.findCustomPoolCached(ctx, b.poolRef)
	if err != nil {
		return proxypoollib.SelectResult{}, err
	}
	excluded := make(map[string]struct{}, len(req.Exclude))
	for _, u := range req.Exclude {
		excluded[u] = struct{}{}
	}
	var matching []models.ProxyEntry
	for _, entry := range pool.Entries {
		if entry.URL == "" {
			continue
		}
		if _, skip := excluded[entry.URL]; skip {
			continue
		}
		if len(req.Countries) > 0 && !countryInList(req.Countries, entry.Country) {
			continue
		}
		matching = append(matching, entry)
	}
	if len(matching) == 0 {
		return proxypoollib.SelectResult{}, nil
	}

	st := b.service.ensureRouterState()
	now := time.Now()
	start := int(st.rrCounter.Add(1)-1) % len(matching)

	var bestFallback *models.ProxyEntry
	var bestUntil time.Time

	st.cooldownMu.Lock()
	for i := 0; i < len(matching); i++ {
		entry := matching[(start+i)%len(matching)]
		cd, cooling := st.cooldowns[entry.URL]
		if !cooling || !cd.until.After(now) {
			st.cooldownMu.Unlock()
			return proxypoollib.SelectResult{
				Proxies: []proxypoollib.ProxyInfo{{URL: entry.URL, Location: entry.Country}},
			}, nil
		}
		if bestFallback == nil || cd.until.Before(bestUntil) {
			cp := entry
			bestFallback = &cp
			bestUntil = cd.until
		}
	}
	st.cooldownMu.Unlock()

	if bestFallback != nil {
		return proxypoollib.SelectResult{
			Proxies: []proxypoollib.ProxyInfo{{URL: bestFallback.URL, Location: bestFallback.Country}},
		}, nil
	}
	return proxypoollib.SelectResult{}, nil
}

func (b *customPoolBackend) ReportFailure(proxyURL string, _ proxypoollib.FailReason, _ bool) {
	if proxyURL == "" {
		return
	}
	st := b.service.ensureRouterState()
	st.cooldownMu.Lock()
	cd := st.cooldowns[proxyURL]
	cd.failures++
	var wait time.Duration
	switch {
	case cd.failures <= 1:
		wait = 15 * time.Second
	case cd.failures == 2:
		wait = 60 * time.Second
	default:
		wait = 5 * time.Minute
	}
	cd.until = time.Now().Add(wait)
	st.cooldowns[proxyURL] = cd
	st.cooldownMu.Unlock()
}

func (b *customPoolBackend) ReportSuccess(proxyURL string, _ time.Duration) {
	if proxyURL == "" {
		return
	}
	st := b.service.ensureRouterState()
	st.cooldownMu.Lock()
	delete(st.cooldowns, proxyURL)
	st.cooldownMu.Unlock()
}

func (s *Service) routerForPool(pool string) *proxypoollib.ProxyRouter {
	st := s.ensureRouterState()
	st.routersMu.Lock()
	defer st.routersMu.Unlock()

	if pool == "" {
		if st.directRouter == nil {
			st.directRouter = proxypoollib.NewRouter(nil)
		}
		return st.directRouter
	}
	if !s.poolAvailable(pool) {
		if st.disabledRtr == nil {
			st.disabledRtr = proxypoollib.NewRouter(disabledBackend{})
		}
		return st.disabledRtr
	}
	if pool == models.DefaultProxyPool {
		if st.autoRouter == nil {
			st.autoRouter = proxypoollib.NewRouter(s.pool.AsBackend())
		}
		return st.autoRouter
	}
	key := strings.ToLower(strings.TrimSpace(pool))
	if r, ok := st.customRouters[key]; ok {
		return r
	}
	r := proxypoollib.NewRouter(&customPoolBackend{service: s, poolRef: pool})
	st.customRouters[key] = r
	return r
}

func makeGuardFunc(allowList netguard.HostAllowList, hasAllowList bool, direct bool) func(string) error {
	return func(targetAddr string) error {
		host, _, err := net.SplitHostPort(targetAddr)
		if err != nil {
			host = targetAddr
		}
		if hasAllowList {
			if err := allowList.Check(host); err != nil {
				return err
			}
		}
		if !direct {
			if _, public := netguard.PublicHostLiteral(host); !public {
				return fmt.Errorf("%w: %q", netguard.ErrBlockedAddress, host)
			}
		}
		return nil
	}
}

func makeDirectDial(ipv4Only bool, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ip, err := netguard.ResolvePublic(ctx, net.DefaultResolver, host, ipv4Only)
		if err != nil {
			return nil, err
		}
		if ipv4Only {
			network = "tcp4"
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
}

// ResolvePolicy resolves the effective RoutePolicy and pool name for providerID.
func (s *Service) ResolvePolicy(ctx context.Context, providerID string, overrides ProxyRouteOverrides) (proxypoollib.RoutePolicy, string, error) {
	var cfg models.ProviderProxyConfig
	if !overrides.ForceDirect {
		if overrides.ExplicitConfig != nil {
			cfg = *overrides.ExplicitConfig
		} else if providerID != "" {
			var err error
			cfg, err = s.providerProxyConfig(ctx, providerID)
			if err != nil {
				return proxypoollib.RoutePolicy{}, "", err
			}
		}
	}

	direct := overrides.ForceDirect || cfg.Pool == ""
	fallback := proxypoollib.FallbackFail
	if overrides.Fallback != "" {
		fallback = proxypoollib.FallbackMode(overrides.Fallback)
	} else if cfg.Fallback != "" {
		fallback = proxypoollib.FallbackMode(cfg.Fallback)
	}
	if overrides.AllowDirectFallback != nil && !*overrides.AllowDirectFallback {
		fallback = proxypoollib.FallbackFail
	}

	if !direct && !s.poolAvailable(cfg.Pool) && fallback == proxypoollib.FallbackDirect {
		direct = true
	}

	countries := overrides.DefaultCountries
	if len(cfg.Countries) > 0 {
		countries = cfg.Countries
	}
	if len(overrides.Countries) > 0 {
		countries = overrides.Countries
	}

	stickyKey := overrides.StickyKey
	stickyTTL := overrides.StickyTTL
	if stickyKey == "" && cfg.StickyTTLSeconds > 0 {
		stickyKey = "provider:" + providerID
		stickyTTL = time.Duration(cfg.StickyTTLSeconds) * time.Second
	}

	var avoid []string
	if !direct && providerID != "" {
		avoid = s.AvoidedExits(providerID)
	}
	if len(overrides.Avoid) > 0 {
		avoid = append(avoid, overrides.Avoid...)
	}

	return proxypoollib.RoutePolicy{
		Direct:      direct,
		Countries:   countries,
		Fallback:    fallback,
		DialTimeout: overrides.DialTimeout,
		StickyKey:   stickyKey,
		StickyTTL:   stickyTTL,
		Avoid:       avoid,
		Guard:       makeGuardFunc(overrides.AllowList, overrides.HasAllowList, direct),
		DirectDial:  makeDirectDial(overrides.IPv4Only, overrides.DialTimeout),
	}, cfg.Pool, nil
}

// RouterHTTPTransport is an http.RoundTripper bound to the proxy router with
// per-client avoid list support.
type RouterHTTPTransport struct {
	service *Service
	opts    HTTPTransportOptions

	avoidMu    sync.Mutex
	localAvoid []string
}

// AddAvoid adds proxyURL to this transport's local avoid list and optionally
// records a provider-scoped cooldown.
func (t *RouterHTTPTransport) AddAvoid(proxyURL string, cooldown time.Duration) {
	if t == nil || proxyURL == "" {
		return
	}
	t.avoidMu.Lock()
	found := false
	for _, existing := range t.localAvoid {
		if existing == proxyURL {
			found = true
			break
		}
	}
	if !found {
		t.localAvoid = append(t.localAvoid, proxyURL)
	}
	t.avoidMu.Unlock()
	if cooldown > 0 && t.opts.ProviderID != "" {
		t.service.AvoidExit(t.opts.ProviderID, proxyURL, cooldown)
	}
}

func (t *RouterHTTPTransport) localAvoids() []string {
	t.avoidMu.Lock()
	defer t.avoidMu.Unlock()
	return append([]string(nil), t.localAvoid...)
}

// NewHTTPTransport builds a port-less http.RoundTripper that routes each
// request according to the provider's live proxy preferences.
func (s *Service) NewHTTPTransport(opts HTTPTransportOptions) *RouterHTTPTransport {
	return &RouterHTTPTransport{service: s, opts: opts}
}

// RoundTrip executes req through the proxy router without opening any host port.
func (t *RouterHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	overrides := t.opts.Overrides
	overrides.Avoid = append(append([]string(nil), overrides.Avoid...), t.localAvoids()...)

	policy, poolName, err := t.service.ResolvePolicy(ctx, t.opts.ProviderID, overrides)
	if err != nil {
		return nil, err
	}
	if policy.Direct {
		poolName = ""
	}
	rtr := t.service.routerForPool(poolName)
	observer := &proxypoollib.RouteObserver{
		OnSuccess: func(proxyURL string, _ bool, _ time.Duration) {
			if t.opts.OnResolved != nil {
				t.opts.OnResolved(proxyURL)
			}
		},
		OnFailure: func(proxyURL string, _ bool, reason proxypoollib.FailReason, _ bool, err error) {
			if t.opts.OnResolved != nil && proxyURL != "" {
				t.opts.OnResolved(proxyURL)
			}
			if proxyURL != "" && t.service != nil {
				t.service.currentLogger().Debug("Proxy route attempt fails",
					"plugin_id", t.opts.PluginID,
					"type", t.opts.TypeKey,
					"proxy_url", redactProxyURL(proxyURL),
					"reason", string(reason),
					"error", err.Error(),
				)
			}
		},
	}
	rt := rtr.Transport(func(*http.Request) (proxypoollib.RoutePolicy, error) {
		return policy, nil
	}, &proxypoollib.TransportOptions{
		Observer:        observer,
		DirectTransport: t.opts.DirectTransport,
	})
	return rt.RoundTrip(req)
}

// DialRoute dials targetAddr on behalf of a Docker container using providerID's
// proxy preferences and allowList.
func (s *Service) DialRoute(ctx context.Context, providerID string, allowList netguard.HostAllowList, targetAddr string) (net.Conn, string, error) {
	policy, poolName, err := s.ResolvePolicy(ctx, providerID, ProxyRouteOverrides{
		AllowList:    allowList,
		HasAllowList: true,
	})
	if err != nil {
		return nil, "", err
	}
	if policy.Direct {
		poolName = ""
	}
	rtr := s.routerForPool(poolName)
	conn, meta, err := rtr.DialContext(ctx, policy, "tcp", targetAddr)
	if err != nil {
		return nil, meta.ProxyURL, err
	}
	return conn, meta.ProxyURL, nil
}

// RoundTripRoute executes an HTTP request on behalf of a Docker container
// using providerID's proxy preferences and allowList.
func (s *Service) RoundTripRoute(req *http.Request, providerID string, allowList netguard.HostAllowList) (*http.Response, string, error) {
	var resolvedProxy string
	tr := s.NewHTTPTransport(HTTPTransportOptions{
		ProviderID: providerID,
		Overrides: ProxyRouteOverrides{
			AllowList:    allowList,
			HasAllowList: true,
		},
		OnResolved: func(proxyURL string) {
			resolvedProxy = proxyURL
		},
	})
	resp, err := tr.RoundTrip(req)
	return resp, resolvedProxy, err
}

// IsTLSOrDNSError reports whether err is a structural TLS or DNS fault.
func IsTLSOrDNSError(err error) bool {
	var certErr *tls.CertificateVerificationError
	var headerErr tls.RecordHeaderError
	var dnsErr *net.DNSError
	return errors.As(err, &certErr) || errors.As(err, &headerErr) || errors.As(err, &dnsErr)
}
