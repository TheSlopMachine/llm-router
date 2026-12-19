package proxypool

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

// A parked exit is a proxy that answered one provider with a limit or a
// block. Normal selection skips it until its park ends. When no unparked exit
// connects, the router still tries parked exits of that provider, the
// soonest-ending park first: an upstream that misreports a limit must not
// keep a working exit out of use for the whole park.
const (
	// freshAttempts bounds the unparked exits one request tries before it
	// falls back to parked ones.
	freshAttempts = 3
	// lastResortLimit bounds the parked exits one request tries.
	lastResortLimit = 10
)

type parkKey struct {
	providerID string
	proxyURL   string
}

// exitPark keeps the park length so a failed last-resort try parks the
// exit again for the same time.
type exitPark struct {
	until    time.Time
	duration time.Duration
}

// exitParks holds the parks of every provider, the exit of each provider's
// latest Docker tunnel, and the open Docker tunnels per exit.
type exitParks struct {
	mu        sync.Mutex
	parks     map[parkKey]exitPark
	lastExits map[string]string
	tunnels   map[parkKey]map[*parkedTunnel]struct{}
}

func newExitParks() *exitParks {
	return &exitParks{
		parks:     make(map[parkKey]exitPark),
		lastExits: make(map[string]string),
		tunnels:   make(map[parkKey]map[*parkedTunnel]struct{}),
	}
}

// ParkExit parks proxyURL for providerID for ttl and closes that provider's
// Docker tunnels through it, so a container reconnects through another exit.
func (s *Service) ParkExit(providerID, proxyURL string, ttl time.Duration) {
	if s == nil || providerID == "" || proxyURL == "" || ttl <= 0 {
		return
	}
	parks := s.ensureRouterState().parks
	key := parkKey{providerID: providerID, proxyURL: proxyURL}
	now := time.Now()
	parks.mu.Lock()
	for existingKey, park := range parks.parks {
		if !park.until.After(now) {
			delete(parks.parks, existingKey)
		}
	}
	parks.parks[key] = exitPark{until: now.Add(ttl), duration: ttl}
	open := parks.tunnels[key]
	delete(parks.tunnels, key)
	parks.mu.Unlock()
	for tunnel := range open {
		_ = tunnel.Conn.Close()
	}
}

// ParkDockerExit parks the exit of providerID's latest Docker tunnel. It
// reports false when that tunnel went direct or none was opened yet.
func (s *Service) ParkDockerExit(providerID string, ttl time.Duration) bool {
	if s == nil || providerID == "" {
		return false
	}
	parks := s.ensureRouterState().parks
	parks.mu.Lock()
	proxyURL := parks.lastExits[providerID]
	parks.mu.Unlock()
	if proxyURL == "" {
		return false
	}
	s.ParkExit(providerID, proxyURL, ttl)
	return true
}

// ParkedExits returns the exits parked for providerID.
func (s *Service) ParkedExits(providerID string) []string {
	if s == nil || providerID == "" {
		return nil
	}
	parks := s.ensureRouterState().parks
	now := time.Now()
	parks.mu.Lock()
	defer parks.mu.Unlock()
	var parked []string
	for key, park := range parks.parks {
		if !park.until.After(now) {
			delete(parks.parks, key)
			continue
		}
		if key.providerID == providerID {
			parked = append(parked, key.proxyURL)
		}
	}
	return parked
}

// lastResortExits returns at most lastResortLimit parked exits of
// providerID that the pool still serves for countries, soonest-ending park
// first. Exits in skip are left out: the caller avoids them for its own
// reasons.
func (s *Service) lastResortExits(ctx context.Context, providerID, pool string, countries, skip []string) []string {
	type candidate struct {
		proxyURL string
		until    time.Time
	}
	parks := s.ensureRouterState().parks
	now := time.Now()
	var candidates []candidate
	parks.mu.Lock()
	for key, park := range parks.parks {
		if key.providerID == providerID && park.until.After(now) && !slices.Contains(skip, key.proxyURL) {
			candidates = append(candidates, candidate{proxyURL: key.proxyURL, until: park.until})
		}
	}
	parks.mu.Unlock()
	// Every proxied request and container connection passes here; reading
	// the pool is skipped while the provider has no parks.
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return a.until.Compare(b.until) })
	served := s.servedExits(ctx, pool, countries)
	var exits []string
	for _, entry := range candidates {
		if !served[entry.proxyURL] {
			continue
		}
		exits = append(exits, entry.proxyURL)
		if len(exits) == lastResortLimit {
			break
		}
	}
	return exits
}

// servedExits returns the exits pool serves for countries: live proxies of
// the free pool, or the entries of a custom pool. A failed custom pool
// lookup serves nothing.
func (s *Service) servedExits(ctx context.Context, pool string, countries []string) map[string]bool {
	served := make(map[string]bool)
	matches := func(country string) bool {
		if len(countries) == 0 {
			return true
		}
		return slices.ContainsFunc(countries, func(wanted string) bool { return strings.EqualFold(wanted, country) })
	}
	if pool == models.DefaultProxyPool {
		for _, state := range s.aliveStates() {
			if matches(state.Location) {
				served[state.URL] = true
			}
		}
		return served
	}
	custom, err := s.findCustomPoolCached(ctx, pool)
	if err != nil {
		return served
	}
	for _, entry := range custom.Entries {
		if entry.URL != "" && matches(entry.Country) {
			served[entry.URL] = true
		}
	}
	return served
}

// settleLastResort ends the parks of the last-resort exits a request tried:
// the exit that carried it is unparked, every other one is parked again for
// its previous length. A plugin that still sees the limit parks the carrying
// exit again itself.
func (s *Service) settleLastResort(providerID string, tried []string, carried string) {
	if len(tried) == 0 {
		return
	}
	parks := s.ensureRouterState().parks
	now := time.Now()
	parks.mu.Lock()
	defer parks.mu.Unlock()
	for _, proxyURL := range tried {
		key := parkKey{providerID: providerID, proxyURL: proxyURL}
		park, ok := parks.parks[key]
		if !ok {
			continue
		}
		if proxyURL == carried {
			delete(parks.parks, key)
			continue
		}
		park.until = now.Add(park.duration)
		parks.parks[key] = park
	}
}

// lastResort is the parked-exit fallback of one request. The backend reads
// it from the request context.
type lastResort struct {
	mu        sync.Mutex
	exits     []string
	fresh     int
	tried     []string
	exhausted bool
}

type lastResortContextKey struct{}

func withLastResort(ctx context.Context, fallback *lastResort) context.Context {
	return context.WithValue(ctx, lastResortContextKey{}, fallback)
}

// next hands out the next parked exit, or "" when none is left.
func (l *lastResort) next() string {
	if len(l.tried) == len(l.exits) {
		return ""
	}
	proxyURL := l.exits[len(l.tried)]
	l.tried = append(l.tried, proxyURL)
	return proxyURL
}

func (l *lastResort) triedExits() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.tried...)
}

// lastResortBackend serves parked exits once the wrapped backend has no
// unparked exit for the request or freshAttempts of them failed. Requests
// without a lastResort in their context see the wrapped backend unchanged.
type lastResortBackend struct {
	inner proxypoollib.Backend
}

func (b *lastResortBackend) Select(ctx context.Context, request proxypoollib.SelectRequest) (proxypoollib.SelectResult, error) {
	fallback, _ := ctx.Value(lastResortContextKey{}).(*lastResort)
	if fallback == nil {
		return b.inner.Select(ctx, request)
	}
	fallback.mu.Lock()
	exhausted := fallback.exhausted || fallback.fresh >= freshAttempts
	fallback.mu.Unlock()
	// unserved is what the request gets when no parked exit is left either:
	// the wrapped backend's own answer, so a timeout still reads as one.
	var unserved proxypoollib.SelectResult
	if !exhausted {
		result, err := b.inner.Select(ctx, request)
		if err != nil || result.Disabled || result.Direct {
			return result, err
		}
		if len(result.Proxies) > 0 && result.Proxies[0].URL != "" {
			fallback.mu.Lock()
			fallback.fresh++
			fallback.mu.Unlock()
			return result, nil
		}
		if ctx.Err() != nil {
			return result, nil
		}
		unserved = result
	}
	fallback.mu.Lock()
	fallback.exhausted = true
	proxyURL := fallback.next()
	fallback.mu.Unlock()
	if proxyURL == "" {
		return unserved, nil
	}
	return proxypoollib.SelectResult{Proxies: []proxypoollib.ProxyInfo{{URL: proxyURL}}}, nil
}

func (b *lastResortBackend) ReportFailure(proxyURL string, reason proxypoollib.FailReason, fatal bool) {
	b.inner.ReportFailure(proxyURL, reason, fatal)
}

func (b *lastResortBackend) ReportSuccess(proxyURL string, latency time.Duration) {
	b.inner.ReportSuccess(proxyURL, latency)
}

// prepareLastResort attaches the parked-exit fallback to ctx and widens the
// attempt budget to cover it. skip lists exits the caller avoids on its own.
func (s *Service) prepareLastResort(ctx context.Context, providerID, pool string, policy *proxypoollib.RoutePolicy, skip []string) (context.Context, *lastResort) {
	if policy.Direct || providerID == "" {
		return ctx, nil
	}
	exits := s.lastResortExits(ctx, providerID, pool, policy.Countries, skip)
	if len(exits) == 0 {
		return ctx, nil
	}
	fallback := &lastResort{exits: exits}
	policy.MaxAttempts = freshAttempts + len(exits)
	return withLastResort(ctx, fallback), fallback
}

// parkedTunnel is one open Docker tunnel. ParkExit closes it when its exit
// is parked for its provider.
type parkedTunnel struct {
	net.Conn
	parks *exitParks
	key   parkKey
	once  sync.Once
}

func (s *Service) trackTunnel(providerID, proxyURL string, conn net.Conn) net.Conn {
	parks := s.ensureRouterState().parks
	parks.mu.Lock()
	defer parks.mu.Unlock()
	parks.lastExits[providerID] = proxyURL
	if proxyURL == "" {
		return conn
	}
	key := parkKey{providerID: providerID, proxyURL: proxyURL}
	tunnel := &parkedTunnel{Conn: conn, parks: parks, key: key}
	if parks.tunnels[key] == nil {
		parks.tunnels[key] = make(map[*parkedTunnel]struct{})
	}
	parks.tunnels[key][tunnel] = struct{}{}
	return tunnel
}

func (t *parkedTunnel) Close() error {
	t.once.Do(func() {
		t.parks.mu.Lock()
		delete(t.parks.tunnels[t.key], t)
		if len(t.parks.tunnels[t.key]) == 0 {
			delete(t.parks.tunnels, t.key)
		}
		t.parks.mu.Unlock()
	})
	return t.Conn.Close()
}
