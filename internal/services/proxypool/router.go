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

// customCooldown backs off a custom pool entry that failed to connect, for
// every provider. It is separate from exit parks, which hold a working exit
// back from one provider after that provider's upstream refused it.
type customCooldown struct {
	failures int
	until    time.Time
}

type routerState struct {
	providerLookup      func(ctx context.Context, providerID string) (models.ProviderProxyConfig, error)
	providerHintsLookup func(ctx context.Context, providerID string) (models.ProviderProxyHints, error)
	onPolicyChanged     func()

	policyMu    sync.RWMutex
	policyCache map[string]models.ProviderProxyConfig
	hintsCache  map[string]models.ProviderProxyHints

	customPoolsMu sync.RWMutex
	customPools   map[string]*models.CustomProxyPool

	routersMu     sync.Mutex
	autoRouter    *proxypoollib.ProxyRouter
	directRouter  *proxypoollib.ProxyRouter
	disabledRtr   *proxypoollib.ProxyRouter
	customRouters map[string]*proxypoollib.ProxyRouter
	roundTrippers map[*proxypoollib.ProxyRouter]http.RoundTripper
	defaultDirect *http.Transport

	cooldownMu sync.Mutex
	cooldowns  map[string]customCooldown
	rrCounter  atomic.Uint64

	parks *exitParks
}

func (s *Service) initRouterState() {
	if s.router != nil {
		return
	}
	s.router = &routerState{
		policyCache:   make(map[string]models.ProviderProxyConfig),
		hintsCache:    make(map[string]models.ProviderProxyHints),
		customPools:   make(map[string]*models.CustomProxyPool),
		customRouters: make(map[string]*proxypoollib.ProxyRouter),
		roundTrippers: make(map[*proxypoollib.ProxyRouter]http.RoundTripper),
		cooldowns:     make(map[string]customCooldown),
		parks:         newExitParks(),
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

// SetProviderHintsLookup wires the callback used to read a provider's static
// plugin proxy hints when not cached.
func (s *Service) SetProviderHintsLookup(fn func(ctx context.Context, providerID string) (models.ProviderProxyHints, error)) {
	st := s.ensureRouterState()
	st.policyMu.Lock()
	st.providerHintsLookup = fn
	st.policyMu.Unlock()
}

// SetOnPolicyChanged wires a callback fired after a pool deletion clears
// proxy settings on referencing providers.
func (s *Service) SetOnPolicyChanged(fn func()) {
	st := s.ensureRouterState()
	st.policyMu.Lock()
	st.onPolicyChanged = fn
	st.policyMu.Unlock()
}

func (s *Service) notifyPolicyChanged() {
	if s == nil || s.router == nil {
		return
	}
	s.router.policyMu.RLock()
	fn := s.router.onPolicyChanged
	s.router.policyMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// InvalidateProviderPolicy drops the cached proxy policy and hints for providerID.
func (s *Service) InvalidateProviderPolicy(providerID string) {
	if s == nil || s.router == nil {
		return
	}
	s.router.policyMu.Lock()
	if providerID == "" {
		s.router.policyCache = make(map[string]models.ProviderProxyConfig)
		s.router.hintsCache = make(map[string]models.ProviderProxyHints)
	} else {
		delete(s.router.policyCache, providerID)
		delete(s.router.hintsCache, providerID)
	}
	s.router.policyMu.Unlock()
}

// ForgetProvider drops the last Docker exit of a removed provider.
func (s *Service) ForgetProvider(providerID string) {
	if s == nil || providerID == "" {
		return
	}
	parks := s.ensureRouterState().parks
	parks.mu.Lock()
	delete(parks.lastExits, providerID)
	parks.mu.Unlock()
}

// invalidateCustomPools drops everything derived from custom pool rows: the
// pool cache, the routers keyed by pool references and the entry cooldowns.
// Routers live per reference string, so without the drop every renamed or
// deleted pool would keep its sticky map and transports forever.
func (s *Service) invalidateCustomPools() {
	if s == nil || s.router == nil {
		return
	}
	st := s.router
	st.customPoolsMu.Lock()
	st.customPools = make(map[string]*models.CustomProxyPool)
	st.customPoolsMu.Unlock()
	// Dropped routers are not closed: Close makes a request that already
	// holds the router fail with "router is closed" on its next proxy
	// attempt. Their idle keep-alive connections expire through the
	// transport idle timeout, and then the router is garbage.
	st.routersMu.Lock()
	for _, router := range st.customRouters {
		delete(st.roundTrippers, router)
	}
	st.customRouters = make(map[string]*proxypoollib.ProxyRouter)
	st.routersMu.Unlock()
	st.cooldownMu.Lock()
	st.cooldowns = make(map[string]customCooldown)
	st.cooldownMu.Unlock()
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
	if st.defaultDirect != nil {
		st.defaultDirect.CloseIdleConnections()
		st.defaultDirect = nil
	}
	st.customRouters = make(map[string]*proxypoollib.ProxyRouter)
	st.roundTrippers = make(map[*proxypoollib.ProxyRouter]http.RoundTripper)
	st.routersMu.Unlock()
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

func (s *Service) providerProxyHints(ctx context.Context, providerID string) (models.ProviderProxyHints, error) {
	if providerID == "" {
		return models.ProviderProxyHints{}, nil
	}
	st := s.ensureRouterState()
	st.policyMu.RLock()
	cached, ok := st.hintsCache[providerID]
	lookup := st.providerHintsLookup
	st.policyMu.RUnlock()
	if ok {
		return cached, nil
	}
	if lookup == nil {
		return models.ProviderProxyHints{}, nil
	}
	hints, err := lookup(ctx, providerID)
	if err != nil {
		return models.ProviderProxyHints{}, err
	}
	st.policyMu.Lock()
	st.hintsCache[providerID] = hints
	st.policyMu.Unlock()
	return hints, nil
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
	hints, err := s.providerProxyHints(ctx, providerID)
	if err != nil {
		return false, err
	}
	if !hints.DirectFallbackAllowed() {
		return false, nil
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
	now := time.Now()
	st.cooldownMu.Lock()
	pruneCooldownsLocked(st.cooldowns, now)
	cd := st.cooldowns[proxyURL]
	cd.failures++
	var wait time.Duration
	switch {
	case cd.failures <= 1:
		wait = 15 * time.Second
	case cd.failures == 2:
		wait = 60 * time.Second
	default:
		wait = customCooldownMax
	}
	cd.until = now.Add(wait)
	st.cooldowns[proxyURL] = cd
	st.cooldownMu.Unlock()
}

// customCooldownMax is the longest backoff of a failing custom pool entry.
const customCooldownMax = 5 * time.Minute

// pruneCooldownsLocked forgets entries whose backoff ended more than
// customCooldownMax ago. Only a success deletes an entry otherwise, so a
// proxy that never succeeds again, or leaves its pool, would stay forever. The
// grace period keeps the failure count for a retry right after the backoff
// ends, so a failing entry still escalates.
func pruneCooldownsLocked(cooldowns map[string]customCooldown, now time.Time) {
	for proxyURL, cd := range cooldowns {
		if now.Sub(cd.until) > customCooldownMax {
			delete(cooldowns, proxyURL)
		}
	}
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
			st.autoRouter = proxypoollib.NewRouter(&lastResortBackend{inner: s.pool.AsBackend()})
		}
		return st.autoRouter
	}
	key := strings.ToLower(strings.TrimSpace(pool))
	if r, ok := st.customRouters[key]; ok {
		return r
	}
	r := proxypoollib.NewRouter(&lastResortBackend{inner: &customPoolBackend{service: s, poolRef: pool}})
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

func makeDirectDial(setting netguard.IPv6Setting, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout}
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		network, ipv4Only, err := setting.Network(ctx)
		if err != nil {
			return nil, err
		}
		ip, err := netguard.ResolvePublic(ctx, net.DefaultResolver, host, ipv4Only)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
}

// ResolvePolicy resolves the effective RoutePolicy and pool name for providerID.
func (s *Service) ResolvePolicy(ctx context.Context, providerID string, overrides ProxyRouteOverrides) (proxypoollib.RoutePolicy, string, error) {
	var cfg models.ProviderProxyConfig
	var hints models.ProviderProxyHints
	if providerID != "" {
		var err error
		hints, err = s.providerProxyHints(ctx, providerID)
		if err != nil {
			return proxypoollib.RoutePolicy{}, "", err
		}
	}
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

	allowDirectFallback := hints.DirectFallbackAllowed()
	if overrides.AllowDirectFallback != nil && !*overrides.AllowDirectFallback {
		allowDirectFallback = false
	}
	defaultCountries := hints.DefaultCountries
	if len(overrides.DefaultCountries) > 0 {
		defaultCountries = overrides.DefaultCountries
	}

	direct := overrides.ForceDirect || cfg.Pool == ""
	fallback := proxypoollib.FallbackFail
	if overrides.Fallback != "" {
		fallback = proxypoollib.FallbackMode(overrides.Fallback)
	} else if cfg.Fallback != "" {
		fallback = proxypoollib.FallbackMode(cfg.Fallback)
	}
	if !allowDirectFallback {
		fallback = proxypoollib.FallbackFail
	}

	if !direct && !s.poolAvailable(cfg.Pool) && fallback == proxypoollib.FallbackDirect {
		direct = true
	}

	countries := defaultCountries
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
		avoid = s.ParkedExits(providerID)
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
		DirectDial:  makeDirectDial(s.directIPv6, overrides.DialTimeout),
	}, cfg.Pool, nil
}

const maxLocalAvoid = 256

type routeContextKey struct{}

type routeCall struct {
	policy    proxypoollib.RoutePolicy
	onSuccess func(proxyURL string, direct bool, latency time.Duration)
	onFailure func(proxyURL string, direct bool, reason proxypoollib.FailReason, fatal bool, err error)
}

func routeCallFromContext(ctx context.Context) *routeCall {
	call, _ := ctx.Value(routeContextKey{}).(*routeCall)
	return call
}

func (s *Service) sharedDirectTransport() *http.Transport {
	st := s.ensureRouterState()
	st.routersMu.Lock()
	defer st.routersMu.Unlock()
	if st.defaultDirect == nil {
		st.defaultDirect = &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		}
	}
	return st.defaultDirect
}

func (s *Service) sharedRoundTripper(rtr *proxypoollib.ProxyRouter) http.RoundTripper {
	directTransport := s.sharedDirectTransport()
	st := s.ensureRouterState()
	st.routersMu.Lock()
	defer st.routersMu.Unlock()
	if st.roundTrippers == nil {
		st.roundTrippers = make(map[*proxypoollib.ProxyRouter]http.RoundTripper)
	}
	if cached, ok := st.roundTrippers[rtr]; ok {
		return cached
	}
	rt := rtr.Transport(func(req *http.Request) (proxypoollib.RoutePolicy, error) {
		call := routeCallFromContext(req.Context())
		if call == nil {
			return proxypoollib.RoutePolicy{}, errors.New("missing proxy route policy")
		}
		return call.policy, nil
	}, &proxypoollib.TransportOptions{
		DirectTransport: directTransport,
	})
	st.roundTrippers[rtr] = rt
	return rt
}

// RouterHTTPTransport is an http.RoundTripper bound to the proxy router with
// per-client avoid list support.
type RouterHTTPTransport struct {
	service *Service
	opts    HTTPTransportOptions

	avoidMu    sync.Mutex
	localAvoid []string

	cachedMu   sync.Mutex
	cachedRtr  *proxypoollib.ProxyRouter
	cachedRT   http.RoundTripper
	activeCall atomic.Pointer[routeCall]
}

// AddAvoid adds proxyURL to this transport's local avoid list and, with a
// cooldown, parks it for the provider.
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
		if len(t.localAvoid) >= maxLocalAvoid {
			copy(t.localAvoid, t.localAvoid[1:])
			t.localAvoid = t.localAvoid[:maxLocalAvoid-1]
		}
		t.localAvoid = append(t.localAvoid, proxyURL)
	}
	t.avoidMu.Unlock()
	if cooldown > 0 && t.opts.ProviderID != "" {
		t.service.ParkExit(t.opts.ProviderID, proxyURL, cooldown)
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
	// A client's own avoid list stays out of the fallback: rotate_proxy must
	// not get the exit it just left back.
	ctx, fallback := t.service.prepareLastResort(ctx, t.opts.ProviderID, poolName, &policy, overrides.Avoid)
	carried := ""
	var carriedMu sync.Mutex
	onSuccess := func(proxyURL string, _ bool, _ time.Duration) {
		carriedMu.Lock()
		carried = proxyURL
		carriedMu.Unlock()
		if t.opts.OnResolved != nil {
			t.opts.OnResolved(proxyURL)
		}
	}
	onFailure := func(proxyURL string, _ bool, reason proxypoollib.FailReason, _ bool, err error) {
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
	}
	call := &routeCall{policy: policy, onSuccess: onSuccess, onFailure: onFailure}
	ctx = context.WithValue(ctx, routeContextKey{}, call)
	directTransport := t.opts.DirectTransport
	if directTransport == nil {
		directTransport = t.service.sharedDirectTransport()
	}
	var rt http.RoundTripper
	if t.opts.DirectTransport == nil && t.opts.OnResolved == nil && fallback == nil {
		rt = t.service.sharedRoundTripper(rtr)
	} else if t.activeCall.CompareAndSwap(nil, call) {
		defer t.activeCall.Store(nil)
		t.cachedMu.Lock()
		if t.cachedRtr == rtr && t.cachedRT != nil {
			rt = t.cachedRT
			t.cachedMu.Unlock()
		} else {
			observer := &proxypoollib.RouteObserver{
				OnSuccess: func(proxyURL string, direct bool, latency time.Duration) {
					if active := t.activeCall.Load(); active != nil && active.onSuccess != nil {
						active.onSuccess(proxyURL, direct, latency)
					}
				},
				OnFailure: func(proxyURL string, direct bool, reason proxypoollib.FailReason, fatal bool, err error) {
					if active := t.activeCall.Load(); active != nil && active.onFailure != nil {
						active.onFailure(proxyURL, direct, reason, fatal, err)
					}
				},
			}
			rt = rtr.Transport(func(r *http.Request) (proxypoollib.RoutePolicy, error) {
				c := routeCallFromContext(r.Context())
				if c == nil {
					return proxypoollib.RoutePolicy{}, errors.New("missing proxy route policy")
				}
				return c.policy, nil
			}, &proxypoollib.TransportOptions{
				Observer:        observer,
				DirectTransport: directTransport,
			})
			t.cachedRtr = rtr
			t.cachedRT = rt
			t.cachedMu.Unlock()
		}
	} else {
		observer := &proxypoollib.RouteObserver{
			OnSuccess: onSuccess,
			OnFailure: onFailure,
		}
		rt = rtr.Transport(func(*http.Request) (proxypoollib.RoutePolicy, error) {
			return policy, nil
		}, &proxypoollib.TransportOptions{
			Observer:        observer,
			DirectTransport: directTransport,
		})
	}
	resp, err := rt.RoundTrip(req.WithContext(ctx))
	if fallback != nil {
		carriedMu.Lock()
		used := carried
		carriedMu.Unlock()
		if err != nil {
			used = ""
		}
		t.service.settleLastResort(t.opts.ProviderID, fallback.triedExits(), used)
	}
	return resp, err
}

// DialRoute dials targetAddr on behalf of a Docker container using providerID's
// proxy preferences and allowList. Without an operator sticky setting the
// provider keeps one exit until it fails or is parked, so a parked exit is
// the one that served the plugin's failed call.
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
	if policy.StickyKey == "" && providerID != "" {
		policy.StickyKey = "docker:" + providerID
	}
	rtr := s.routerForPool(poolName)
	ctx, fallback := s.prepareLastResort(ctx, providerID, poolName, &policy, nil)
	conn, meta, err := rtr.DialContext(ctx, policy, "tcp", targetAddr)
	if fallback != nil {
		carried := meta.ProxyURL
		if err != nil {
			carried = ""
		}
		s.settleLastResort(providerID, fallback.triedExits(), carried)
	}
	if err != nil {
		return nil, meta.ProxyURL, err
	}
	return s.trackTunnel(providerID, meta.ProxyURL, conn), meta.ProxyURL, nil
}

// IsTLSOrDNSError reports whether err is a structural TLS or DNS fault.
func IsTLSOrDNSError(err error) bool {
	var certErr *tls.CertificateVerificationError
	var headerErr tls.RecordHeaderError
	var dnsErr *net.DNSError
	return errors.As(err, &certErr) || errors.As(err, &headerErr) || errors.As(err, &dnsErr)
}
