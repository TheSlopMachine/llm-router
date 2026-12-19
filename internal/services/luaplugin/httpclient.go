package luaplugin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
	lua "github.com/yuin/gopher-lua"
)

// Plugin HTTP client budgets: one place for every timeout and size bound
// on the Lua request path.
const (
	defaultHTTPTimeoutMs = 60000
	minHTTPTimeoutMs     = 1000
	maxHTTPTimeoutMs     = 900000

	// directIdleTimeout bounds an idle direct connection even when an
	// execution never reaches its end, such as a stuck job.
	directIdleTimeout = 30 * time.Second

	// maxResponseBody caps buffered upstream bodies. Sized for the
	// largest feed body (proxifly list, ~18MB JSON).
	maxResponseBody = 32 << 20

	// streamErrBodyLimit caps the upstream body embedded in non-2xx stream
	// error messages.
	streamErrBodyLimit = 64 << 10
	// streamChunkSize is the read buffer for on_chunk mode.
	streamChunkSize = 32 << 10
	// streamScannerMin/Max bound the on_line scanner buffer.
	streamScannerMin = 64 << 10
	streamScannerMax = 1 << 20
)

// ssrfGuard validates every hop against the plugin allow-list and the
// netguard public-address policy. The address policy applies even when the
// plugin holds a wildcard allow_host.
type ssrfGuard struct {
	allowList netguard.HostAllowList
	resolver  netguard.Resolver
}

func newSSRFGuard(allowHosts []string) *ssrfGuard {
	return &ssrfGuard{allowList: netguard.NewHostAllowList(allowHosts), resolver: net.DefaultResolver}
}

func (g *ssrfGuard) checkHost(host string) error {
	return g.allowList.Check(host)
}

func (g *ssrfGuard) checkURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme %q not allowed: only http/https", u.Scheme)
	}
	if err := g.checkHost(u.Hostname()); err != nil {
		return nil, err
	}
	return u, nil
}

// resolveAndPick resolves hostname and returns the first public IP through
// netguard. Dial targets the validated IP directly, closing DNS rebinding
// between check and dial.
func (g *ssrfGuard) resolveAndPick(ctx context.Context, hostname string, ipv4Only bool) (net.IP, error) {
	return netguard.ResolvePublic(ctx, g.resolver, hostname, ipv4Only)
}

// httpClientProxyOptions holds parsed llm_router.http_client({ proxy = ... }).
type httpClientProxyOptions struct {
	enabled   bool
	session   string
	countries []string
	fallback  string
}

func parseHTTPClientProxyOptions(L *lua.LState, value lua.LValue) httpClientProxyOptions {
	if b, ok := value.(lua.LBool); ok {
		return httpClientProxyOptions{enabled: bool(b)}
	}
	tbl, ok := value.(*lua.LTable)
	if !ok {
		L.RaiseError("llm_router.http_client: proxy must be a boolean or table")
		return httpClientProxyOptions{}
	}
	opts := httpClientProxyOptions{enabled: true}
	tbl.ForEach(func(k, v lua.LValue) {
		key, ok := k.(lua.LString)
		if !ok {
			L.RaiseError("llm_router.http_client: proxy keys must be strings")
			return
		}
		switch string(key) {
		case "session":
			s, ok := v.(lua.LString)
			if !ok {
				L.RaiseError("llm_router.http_client: proxy.session must be a string")
				return
			}
			opts.session = strings.TrimSpace(string(s))
		case "countries":
			list, ok := v.(*lua.LTable)
			if !ok {
				L.RaiseError("llm_router.http_client: proxy.countries must be an array of strings")
				return
			}
			for i := 1; i <= list.Len(); i++ {
				s, ok := list.RawGetInt(i).(lua.LString)
				if !ok {
					L.RaiseError("llm_router.http_client: proxy.countries[%d] must be a string", i)
					return
				}
				code := strings.ToUpper(strings.TrimSpace(string(s)))
				if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
					L.RaiseError("llm_router.http_client: invalid country code %q", string(s))
					return
				}
				opts.countries = append(opts.countries, code)
			}
		case "fallback":
			s, ok := v.(lua.LString)
			if !ok {
				L.RaiseError("llm_router.http_client: proxy.fallback must be a string")
				return
			}
			fb := strings.ToLower(strings.TrimSpace(string(s)))
			if fb != "fail" && fb != "direct" {
				L.RaiseError("llm_router.http_client: proxy.fallback must be \"fail\" or \"direct\"")
				return
			}
			opts.fallback = fb
		default:
			L.RaiseError("llm_router.http_client: unknown proxy option %q", string(key))
		}
	})
	return opts
}

// pluginHTTPClient is the Go backing of llm_router.http_client.
type pluginHTTPClient struct {
	ctx    *executionContext
	guard  *ssrfGuard
	client *http.Client
	// directTransport keeps connections alive for the requests of one
	// execution; closeIdleConnections ends them with it.
	directTransport *http.Transport
	ipv4Only        bool
	// timeout bounds one attempt; every key attempt gets a fresh budget.
	timeout time.Duration
	// proxyClients caches one transport per resolved proxy URL: handlers
	// issuing several requests through one client (image fan-out loops)
	// reuse connections instead of rebuilding the transport per request.
	proxyMu      sync.Mutex
	proxyClients map[string]*http.Client
	// routerTransport is set when this client routes through proxypool.Service.
	routerTransport *proxypool.RouterHTTPTransport
	lastProxyMu     sync.Mutex
	lastProxyURL    string
	// container binds the client to one container port (open_http): URLs
	// are paths, proxies and the allow-list do not apply.
	container *dockerhost.ContainerHTTP
}

// newContainerHTTPClient builds the open_http client of one container port.
func newContainerHTTPClient(ctx *executionContext, container dockerhost.ContainerHTTP, timeoutMs int) *pluginHTTPClient {
	return &pluginHTTPClient{
		ctx:       ctx,
		guard:     newSSRFGuard(nil),
		client:    container.Client,
		timeout:   time.Duration(timeoutMs) * time.Millisecond,
		container: &container,
	}
}

func newPluginHTTPClient(ctx *executionContext, timeoutMs int, proxyOpts httpClientProxyOptions) *pluginHTTPClient {
	var allowHosts []string
	ipv4Only := ctx != nil && ctx.providerType
	if ctx != nil {
		allowHosts = ctx.allowHosts
	}
	c := &pluginHTTPClient{
		ctx: ctx, guard: newSSRFGuard(allowHosts), ipv4Only: ipv4Only,
		proxyClients: map[string]*http.Client{},
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	c.timeout = timeout

	// Direct transport: the target host is validated against the plugin
	// allow-list and the dial pins the resolved IP, closing DNS rebinding.
	dialer := &net.Dialer{Timeout: timeout}
	directTransport := &http.Transport{
		IdleConnTimeout: directIdleTimeout,
		DialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if err := c.guard.checkHost(host); err != nil {
				return nil, err
			}
			ip, err := c.guard.resolveAndPick(dialCtx, host, c.ipv4Only)
			if err != nil {
				return nil, err
			}
			if c.ipv4Only {
				network = "tcp4"
			}
			return dialer.DialContext(dialCtx, network, net.JoinHostPort(ip.String(), port))
		},
		DialTLSContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if err := c.guard.checkHost(host); err != nil {
				return nil, err
			}
			ip, err := c.guard.resolveAndPick(dialCtx, host, c.ipv4Only)
			if err != nil {
				return nil, err
			}
			if c.ipv4Only {
				network = "tcp4"
			}
			raw, err := dialer.DialContext(dialCtx, network, net.JoinHostPort(ip.String(), port))
			if err != nil {
				return nil, err
			}
			tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
			tlsConn := tls.Client(raw, tlsConfig)
			if err := tlsConn.HandshakeContext(dialCtx); err != nil {
				raw.Close()
				return nil, err
			}
			return tlsConn, nil
		},
	}

	var roundTripper http.RoundTripper = directTransport
	if proxyOpts.enabled && ctx != nil && ctx.proxyService != nil {
		var stickyKey string
		var stickyTTL time.Duration
		if proxyOpts.session != "" {
			stickyKey = "lua:" + ctx.providerID + ":" + proxyOpts.session
			stickyTTL = 15 * time.Minute
		}
		c.routerTransport = ctx.proxyService.NewHTTPTransport(proxypool.HTTPTransportOptions{
			ProviderID:      ctx.providerID,
			PluginID:        ctx.pluginID,
			TypeKey:         ctx.typeKey,
			DirectTransport: directTransport,
			Overrides: proxypool.ProxyRouteOverrides{
				DefaultCountries:    ctx.proxyHints.DefaultCountries,
				Countries:           proxyOpts.countries,
				Fallback:            proxyOpts.fallback,
				AllowDirectFallback: ctx.proxyHints.AllowDirectFallback,
				AllowAutoPool:       ctx.proxyHints.AllowAutoPool,
				StickyKey:           stickyKey,
				StickyTTL:           stickyTTL,
				AllowList:           c.guard.allowList,
				HasAllowList:        true,
				IPv4Only:            c.ipv4Only,
				DialTimeout:         timeout,
			},
			OnResolved: func(proxyURL string) {
				c.lastProxyMu.Lock()
				c.lastProxyURL = proxyURL
				c.lastProxyMu.Unlock()
			},
		})
		roundTripper = c.routerTransport
	}

	c.client = &http.Client{
		Timeout:       timeout,
		Transport:     roundTripper,
		CheckRedirect: c.checkRedirect,
	}
	c.directTransport = directTransport
	if ctx != nil {
		ctx.trackHTTPClient(c)
	}
	return c
}

// closeIdleConnections closes the idle connections of the transports this
// client built. Container clients share the container transport and own none.
func (c *pluginHTTPClient) closeIdleConnections() {
	if c.directTransport != nil {
		c.directTransport.CloseIdleConnections()
	}
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	for _, client := range c.proxyClients {
		client.CloseIdleConnections()
	}
}

// proxyClient returns the cached client for one explicit proxy URL,
// building its transport once.
func (c *pluginHTTPClient) proxyClient(proxyURL string) (*http.Client, error) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	if client, ok := c.proxyClients[proxyURL]; ok {
		return client, nil
	}
	transport, err := proxypool.TransportFor(proxyURL, c.timeout)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: c.timeout, Transport: transport, CheckRedirect: c.checkRedirect}
	c.proxyClients[proxyURL] = client
	return client, nil
}

func (c *pluginHTTPClient) currentLastProxy() string {
	c.lastProxyMu.Lock()
	url := c.lastProxyURL
	c.lastProxyMu.Unlock()
	return url
}

// doSingle executes one plugin HTTP request through an explicit proxy URL
// ("" = auto-routed or direct). No rotation happens here: the plugin selects
// the next proxy itself or calls rotate_proxy. Structural TLS faults on an
// explicit proxied leg mark the proxy dead through the router-owned hook;
// auto-routed requests report faults inside ProxyRouter.RoundTrip.
// EffectiveProxy holds the proxy URL used ("" when direct).
func (c *pluginHTTPClient) doSingle(request *http.Request, proxyURL string) (*http.Response, string, bool, error) {
	if proxyURL == "" {
		c.lastProxyMu.Lock()
		c.lastProxyURL = ""
		c.lastProxyMu.Unlock()
	}
	if err := request.Context().Err(); err != nil {
		c.logRequestCanceled(request, proxyURL, err)
		return nil, proxyURL, proxyURL == "", err
	}
	client := c.client
	direct := true
	if proxyURL != "" {
		proxyClient, proxyError := c.proxyClient(proxyURL)
		if proxyError != nil {
			c.logRequestFailed(request, proxyURL, false, proxyError, 0)
			return nil, proxyURL, false, proxyError
		}
		client = proxyClient
		direct = false
	}
	if request.GetBody != nil {
		if body, bodyError := request.GetBody(); bodyError == nil {
			request.Body = body
		}
	}
	start := time.Now()
	response, requestError := client.Do(request)
	latency := time.Since(start).Milliseconds()
	effectiveProxy := proxyURL
	if proxyURL == "" && c.routerTransport != nil {
		if resolved := c.currentLastProxy(); resolved != "" {
			effectiveProxy = resolved
			direct = false
		}
	}
	if requestError != nil {
		if proxyURL != "" {
			if reason := markDeadReason(requestError); reason != "" {
				c.markDead(proxyURL, reason)
			}
		}
		c.logRequestFailed(request, effectiveProxy, direct, requestError, latency)
		return nil, effectiveProxy, direct, requestError
	}
	c.logRequestCompleted(request, effectiveProxy, response.StatusCode, latency)
	return response, effectiveProxy, direct, nil
}

func (c *pluginHTTPClient) markDead(proxyURL, reason string) {
	if c.ctx == nil || c.ctx.markDead == nil || proxyURL == "" {
		return
	}
	if c.ctx.markDead(proxyURL, reason) && c.ctx.logger != nil {
		c.ctx.logger.Debug("Proxy marked dead",
			"plugin_id", c.ctx.pluginID, "type", c.ctx.typeKey,
			"proxy_url", redactProxyURL(proxyURL), "reason", reason)
	}
}

func redactProxyURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "invalid"
	}
	return parsed.Redacted()
}

// requestEndpoint renders the request target without query or fragment so
// logs never carry secrets.
func requestEndpoint(request *http.Request) string {
	if request == nil || request.URL == nil {
		return ""
	}
	return request.URL.Host + request.URL.Path
}

func (c *pluginHTTPClient) logRequestCompleted(request *http.Request, proxyURL string, status int, latency int64) {
	if c.ctx == nil || c.ctx.logger == nil {
		return
	}
	arguments := []any{
		"plugin_id", c.ctx.pluginID, "type", c.ctx.typeKey,
		"operation", request.Method, "endpoint", requestEndpoint(request),
		"status", status, "latency_ms", latency,
		"timeout_ms", c.timeout.Milliseconds(),
	}
	if proxyURL != "" {
		arguments = append(arguments, "proxy_url", redactProxyURL(proxyURL))
	}
	c.ctx.logger.Debug("Plugin HTTP request completed", arguments...)
}

func (c *pluginHTTPClient) logRequestFailed(request *http.Request, proxyURL string, direct bool, requestError error, latency int64) {
	if c.ctx == nil || c.ctx.logger == nil || requestError == nil {
		return
	}
	reason := markDeadReason(requestError)
	if reason == "" {
		reason = bodyReadReason(requestError)
	}
	if reason == "" {
		reason = "network"
	}
	retryable := !direct && !c.ctx.streamDelivered() && clientContext(c).Err() == nil
	arguments := []any{
		"plugin_id", c.ctx.pluginID, "type", c.ctx.typeKey,
		"operation", request.Method, "endpoint", requestEndpoint(request),
		"reason", reason, "error", requestError.Error(),
		"latency_ms", latency, "timeout_ms", c.timeout.Milliseconds(),
		"retryable", retryable,
	}
	if proxyURL != "" {
		arguments = append(arguments, "proxy_url", redactProxyURL(proxyURL))
	}
	c.ctx.logger.Debug("Plugin HTTP request fails", arguments...)
}

func (c *pluginHTTPClient) logRequestCanceled(request *http.Request, proxyURL string, requestError error) {
	if c.ctx == nil || c.ctx.logger == nil || requestError == nil {
		return
	}
	arguments := []any{
		"plugin_id", c.ctx.pluginID, "type", c.ctx.typeKey,
		"operation", request.Method, "endpoint", requestEndpoint(request),
		"reason", "canceled", "error", requestError.Error(),
	}
	if proxyURL != "" {
		arguments = append(arguments, "proxy_url", redactProxyURL(proxyURL))
	}
	c.ctx.logger.Debug("Plugin HTTP request canceled", arguments...)
}

// checkRedirect validates every redirect hop against the plugin allow-list.
func (c *pluginHTTPClient) checkRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("too many redirects")
	}
	if _, err := c.guard.checkURL(request.URL.String()); err != nil {
		return err
	}
	return nil
}

const (
	httpClientTypeName     = "llm_router_http_client"
	largeResponseThreshold = 1 << 20
)

func (c *pluginHTTPClient) toLua(L *lua.LState) lua.LValue {
	userData := L.NewUserData()
	userData.Value = c
	metatable := L.NewTypeMetatable(httpClientTypeName)
	if metatable.RawGetString("__index") == lua.LNil {
		// Methods are stateless and resolve the receiver from the Lua stack so
		// the shared type metatable never captures an executionContext or
		// redirects calls between clients.
		L.SetField(metatable, "__index", L.SetFuncs(L.NewTable(),
			map[string]lua.LGFunction{
				"request":      luaHTTPClientRequest,
				"stream":       luaHTTPClientStream,
				"rotate_proxy": luaHTTPClientRotateProxy,
			}))
		L.SetField(metatable, "__metatable", lua.LFalse)
	}
	L.SetMetatable(userData, metatable)
	return userData
}

func luaHTTPClientRequest(L *lua.LState) int {
	client := clientFromStack(L)
	if client == nil {
		return 0
	}
	return client.luaRequest(L)
}

func luaHTTPClientStream(L *lua.LState) int {
	client := clientFromStack(L)
	if client == nil {
		return 0
	}
	return client.luaStream(L)
}

func luaHTTPClientRotateProxy(L *lua.LState) int {
	client := clientFromStack(L)
	if client == nil {
		return 0
	}
	return client.luaRotateProxy(L)
}

// Park length bounds of rotate_proxy and llm_router.docker.park_exit, in
// seconds.
const (
	defaultParkSeconds = 300
	maximumParkSeconds = 86400
)

func (c *pluginHTTPClient) luaRotateProxy(L *lua.LState) int {
	cooldown := defaultParkSeconds * time.Second
	if L.GetTop() >= 2 && L.Get(2) != lua.LNil {
		opts, ok := L.Get(2).(*lua.LTable)
		if !ok {
			L.RaiseError("rotate_proxy: options must be a table")
			return 0
		}
		if v := opts.RawGetString("cooldown_seconds"); v != lua.LNil {
			n, ok := v.(lua.LNumber)
			if !ok || float64(n) != float64(int(n)) || int(n) < 1 || int(n) > maximumParkSeconds {
				L.RaiseError("rotate_proxy: cooldown_seconds must be a whole number between 1 and %d", maximumParkSeconds)
				return 0
			}
			cooldown = time.Duration(int(n)) * time.Second
		}
	}
	c.lastProxyMu.Lock()
	lastURL := c.lastProxyURL
	c.lastProxyMu.Unlock()
	if lastURL == "" || c.routerTransport == nil {
		L.Push(lua.LFalse)
		return 1
	}
	c.routerTransport.AddAvoid(lastURL, cooldown)
	L.Push(lua.LTrue)
	return 1
}

func clientFromStack(L *lua.LState) *pluginHTTPClient {
	userData, ok := L.Get(1).(*lua.LUserData)
	if !ok {
		L.RaiseError("http client method called without client")
		return nil
	}
	client, ok := userData.Value.(*pluginHTTPClient)
	if !ok || client == nil {
		L.RaiseError("invalid http client")
		return nil
	}
	return client
}

func clientContext(c *pluginHTTPClient) context.Context {
	if c.ctx != nil && c.ctx.goCtx != nil {
		return c.ctx.goCtx
	}
	return context.Background()
}

func checkCustomHostHeader(L *lua.LState, c *pluginHTTPClient, headers map[string]string) {
	for k, v := range headers {
		if strings.EqualFold(k, "host") {
			if err := c.guard.checkHost(strings.TrimSpace(v)); err != nil {
				L.RaiseError("custom Host header blocked: %s", err.Error())
			}
		}
	}
}

func (c *pluginHTTPClient) buildRequest(L *lua.LState, arguments *lua.LTable) (*http.Request, string) {
	method := strings.ToUpper(strings.TrimSpace(luaTableString(arguments, "method", "GET")))
	rawURL := strings.TrimSpace(luaTableString(arguments, "url", ""))
	if rawURL == "" {
		L.RaiseError("request: url is required")
		return nil, ""
	}
	if c.container != nil {
		return c.buildContainerRequest(L, arguments, method, rawURL)
	}
	targetURL, err := c.guard.checkURL(rawURL)
	if err != nil {
		L.RaiseError("request blocked: %s", err.Error())
		return nil, ""
	}
	proxyURL := ""
	if v := arguments.RawGetString("proxy_url"); v != lua.LNil {
		s, ok := v.(lua.LString)
		if !ok || strings.TrimSpace(string(s)) == "" {
			L.RaiseError("request: proxy_url must be a non-empty string")
			return nil, ""
		}
		proxyURL = strings.TrimSpace(string(s))
		if c.ctx == nil {
			L.RaiseError("request blocked: %s", errProxyNotAdmitted.Error())
			return nil, ""
		}
		if err := c.ctx.admitProxy(clientContext(c), proxyURL); err != nil {
			L.RaiseError("request blocked: %s", err.Error())
			return nil, ""
		}
	}
	headers := luaTableStringMap(arguments, "headers")
	checkCustomHostHeader(L, c, headers)
	var body io.Reader
	var bodyBytes []byte
	if v := arguments.RawGetString("body"); v != lua.LNil {
		if s, ok := v.(lua.LString); ok {
			bodyBytes = []byte(s)
			body = bytes.NewReader(bodyBytes)
		} else {
			L.RaiseError("request: body must be a string")
			return nil, ""
		}
	}
	request, err := http.NewRequestWithContext(clientContext(c), method, targetURL.String(), body)
	if err != nil {
		L.RaiseError("request: %s", err.Error())
		return nil, ""
	}
	if bodyBytes != nil {
		request.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}
	for k, v := range headers {
		if strings.EqualFold(k, "host") {
			request.Host = strings.TrimSpace(v)
			continue
		}
		request.Header.Set(k, v)
	}
	return request, proxyURL
}

// buildContainerRequest builds one open_http request: url is a path on the
// bound container port.
func (c *pluginHTTPClient) buildContainerRequest(L *lua.LState, arguments *lua.LTable, method, path string) (*http.Request, string) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		L.RaiseError("request: open_http clients take a path such as /v1/models, not %q", path)
		return nil, ""
	}
	if arguments.RawGetString("proxy_url") != lua.LNil {
		L.RaiseError("request: open_http clients do not take proxy_url")
		return nil, ""
	}
	headers := luaTableStringMap(arguments, "headers")
	var body io.Reader
	var bodyBytes []byte
	if v := arguments.RawGetString("body"); v != lua.LNil {
		text, ok := v.(lua.LString)
		if !ok {
			L.RaiseError("request: body must be a string")
			return nil, ""
		}
		bodyBytes = []byte(text)
		body = bytes.NewReader(bodyBytes)
	}
	request, err := http.NewRequestWithContext(clientContext(c), method, c.container.BaseURL+path, body)
	if err != nil {
		L.RaiseError("request: %s", err.Error())
		return nil, ""
	}
	if bodyBytes != nil {
		request.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}
	for name, value := range headers {
		if strings.EqualFold(name, "host") {
			L.RaiseError("request: open_http clients do not take a Host header")
			return nil, ""
		}
		request.Header.Set(name, value)
	}
	return request, ""
}

// luaRequest implements client:request({...}) -> (response, err).
func (c *pluginHTTPClient) luaRequest(L *lua.LState) int {
	arguments := L.CheckTable(2)
	request, proxyURL := c.buildRequest(L, arguments)
	if request == nil {
		return 0
	}
	response, effectiveProxy, direct, err := c.doSingle(request, proxyURL)
	if err != nil {
		// Contract is (response, err): nil response first, error table second.
		L.Push(lua.LNil)
		c.pushFault(L, err, direct)
		return 2
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBody))
	if err != nil {
		c.markBodyFault(effectiveProxy, direct, err)
		L.Push(lua.LNil)
		c.pushFault(L, err, direct)
		return 2
	}
	if len(body) >= largeResponseThreshold && c.ctx != nil {
		c.ctx.largeExecution.Store(true)
	}
	out := L.NewTable()
	out.RawSetString("status", lua.LNumber(response.StatusCode))
	headers := L.NewTable()
	for k, vv := range response.Header {
		headers.RawSetString(strings.ToLower(k), lua.LString(strings.Join(vv, ", ")))
	}
	out.RawSetString("headers", headers)
	out.RawSetString("body", lua.LString(string(body)))
	L.Push(out)
	L.Push(lua.LNil)
	return 2
}

// luaStream implements client:stream({...}) -> (response, err), feeding the
// upstream body to on_line (line mode) or on_chunk (raw bytes mode). resp
// carries {status, headers}; err follows the error contract, or nil.
// on_response(response) optionally classifies the head before the body streams:
// its non-nil return aborts with that error table. Without a hook decision
// a non-2xx surfaces as upstream, never as a silent stream.
func (c *pluginHTTPClient) luaStream(L *lua.LState) int {
	arguments := L.CheckTable(2)
	onLine := arguments.RawGetString("on_line")
	onChunk := arguments.RawGetString("on_chunk")
	if onLine == lua.LNil && onChunk == lua.LNil {
		L.RaiseError("stream: on_line or on_chunk callback is required")
		return 0
	}
	if onLine != lua.LNil {
		if _, ok := onLine.(*lua.LFunction); !ok {
			L.RaiseError("stream: on_line must be a function")
			return 0
		}
	}
	if onChunk != lua.LNil {
		if _, ok := onChunk.(*lua.LFunction); !ok {
			L.RaiseError("stream: on_chunk must be a function")
			return 0
		}
	}
	onResponse := arguments.RawGetString("on_response")
	if onResponse != lua.LNil {
		if _, ok := onResponse.(*lua.LFunction); !ok {
			L.RaiseError("stream: on_response must be a function")
			return 0
		}
	}
	request, proxyURL := c.buildRequest(L, arguments)
	if request == nil {
		return 0
	}
	response, effectiveProxy, direct, err := c.doSingle(request, proxyURL)
	if err != nil {
		L.Push(lua.LNil)
		c.pushFault(L, err, direct)
		return 2
	}
	defer response.Body.Close()
	head := responseHead(L, response)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if hookErr := c.runOnResponse(L, onResponse, head); hookErr != nil {
			L.Push(lua.LNil)
			L.Push(hookErr)
			return 2
		}
	} else {
		// Error responses never stream: buffer the bounded body first so
		// the hook classifies with full context (status, headers, body).
		errBody, _ := io.ReadAll(io.LimitReader(response.Body, streamErrBodyLimit))
		head.RawSetString("body", lua.LString(string(errBody)))
		if hookErr := c.runOnResponse(L, onResponse, head); hookErr != nil {
			L.Push(lua.LNil)
			L.Push(hookErr)
			return 2
		}
		L.Push(lua.LNil)
		pushLuaError(L, "server_error", fmt.Sprintf("unexpected status %d: %s", response.StatusCode, string(errBody)))
		return 2
	}
	if callback, ok := onChunk.(*lua.LFunction); ok {
		buffer := make([]byte, streamChunkSize)
		for {
			n, err := response.Body.Read(buffer)
			if n > 0 {
				if callError := protectedCallback(L, callback, lua.LString(string(buffer[:n]))); callError != nil {
					L.Push(lua.LNil)
					pushLuaError(L, "server_error", fmt.Sprintf("on_chunk failed: %s", callError.Error()))
					return 2
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				c.markBodyFault(effectiveProxy, direct, err)
				L.Push(lua.LNil)
				c.pushFault(L, err, direct)
				return 2
			}
		}
		L.Push(head)
		L.Push(lua.LNil)
		return 2
	}
	callback := onLine.(*lua.LFunction)
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, streamScannerMin), streamScannerMax)
	for scanner.Scan() {
		line := scanner.Text()
		if callError := protectedCallback(L, callback, lua.LString(line)); callError != nil {
			L.Push(lua.LNil)
			pushLuaError(L, "server_error", fmt.Sprintf("on_line failed: %s", callError.Error()))
			return 2
		}
	}
	if err := scanner.Err(); err != nil {
		c.markBodyFault(effectiveProxy, direct, err)
		L.Push(lua.LNil)
		c.pushFault(L, err, direct)
		return 2
	}
	L.Push(head)
	L.Push(lua.LNil)
	return 2
}

// responseHead renders the response status line as a Lua table for the
// on_response hook and the stream success value.
func responseHead(L *lua.LState, response *http.Response) *lua.LTable {
	head := L.NewTable()
	head.RawSetString("status", lua.LNumber(response.StatusCode))
	headers := L.NewTable()
	for k, vv := range response.Header {
		headers.RawSetString(strings.ToLower(k), lua.LString(strings.Join(vv, ", ")))
	}
	head.RawSetString("headers", headers)
	return head
}

// runOnResponse invokes the on_response hook (LNil = absent) with the
// response head. A nil hook return accepts the head; a table return aborts
// the stream with that error. Anything else is a plugin bug and raises.
func (c *pluginHTTPClient) runOnResponse(L *lua.LState, hook lua.LValue, head *lua.LTable) lua.LValue {
	if hook == lua.LNil {
		return nil
	}
	callback, ok := hook.(*lua.LFunction)
	if !ok {
		L.RaiseError("stream: on_response must be a function")
		return nil
	}
	top := L.GetTop()
	L.Push(callback)
	L.Push(head)
	if err := L.PCall(1, 1, nil); err != nil {
		L.SetTop(top)
		L.RaiseError("stream: on_response failed: %s", err.Error())
		return nil
	}
	ret := L.Get(-1)
	L.Pop(1)
	if ret == lua.LNil {
		return nil
	}
	tbl, ok := ret.(*lua.LTable)
	if !ok {
		L.RaiseError("stream: on_response must return a table or nil")
		return nil
	}
	return tbl
}

func protectedCallback(L *lua.LState, callback *lua.LFunction, values ...lua.LValue) error {
	top := L.GetTop()
	L.Push(callback)
	for _, a := range values {
		L.Push(a)
	}
	err := L.PCall(len(values), 0, nil)
	L.SetTop(top)
	return err
}

// pushLuaError pushes a terminal error table {message=, code=} onto the stack.
func pushLuaError(L *lua.LState, code, message string) {
	tbl := L.NewTable()
	tbl.RawSetString("message", lua.LString(message))
	tbl.RawSetString("code", lua.LString(code))
	L.Push(tbl)
}

// pushFault pushes a failed exchange as a terminal error table. Network-level
// failures carry transport fields so the plugin can decide on its own whether
// another proxy is worth trying:
//
//	transport    true for a network-level failure
//	reason       dead-mark reason, or "network" when none applies
//	proxy_fault  true when the failure happened on a proxied leg
//	retryable    proxy_fault and no stream output has reached the client yet
//
// Cancellation of the caller context is never a transport failure.
func (c *pluginHTTPClient) pushFault(L *lua.LState, err error, direct bool) {
	if fault, ok := dockerhost.AsFault(err); ok {
		L.Push(dockerFaultTable(L, fault))
		return
	}
	table := L.NewTable()
	table.RawSetString("message", lua.LString(err.Error()))
	table.RawSetString("code", lua.LString("server_error"))
	switch {
	case errors.Is(err, proxypoollib.ErrNoProxy):
		table.RawSetString("status", lua.LNumber(503))
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString("no_proxy"))
		table.RawSetString("proxy_fault", lua.LTrue)
		table.RawSetString("retryable", lua.LFalse)
		L.Push(table)
		return
	case errors.Is(err, apierrors.ErrAutoProxyPoolRejected):
		table.RawSetString("status", lua.LNumber(503))
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString("auto_pool_rejected"))
		table.RawSetString("proxy_fault", lua.LTrue)
		table.RawSetString("retryable", lua.LFalse)
		L.Push(table)
		return
	case errors.Is(err, proxypoollib.ErrProxyDisabled):
		table.RawSetString("status", lua.LNumber(503))
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString("proxy_disabled"))
		table.RawSetString("proxy_fault", lua.LTrue)
		table.RawSetString("retryable", lua.LFalse)
		L.Push(table)
		return
	case errors.Is(err, proxypoollib.ErrProxyTimeout):
		table.RawSetString("status", lua.LNumber(503))
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString("proxy_timeout"))
		table.RawSetString("proxy_fault", lua.LTrue)
		table.RawSetString("retryable", lua.LFalse)
		L.Push(table)
		return
	case errors.Is(err, proxypoollib.ErrTargetBlocked):
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString("target_blocked"))
		table.RawSetString("proxy_fault", lua.LFalse)
		table.RawSetString("retryable", lua.LFalse)
		L.Push(table)
		return
	}
	if isNetworkFailure(err) && clientContext(c).Err() == nil {
		reason := markDeadReason(err)
		if reason == "" {
			reason = bodyReadReason(err)
		}
		if reason == "" {
			reason = "network"
		}
		proxyFault := !direct
		table.RawSetString("transport", lua.LTrue)
		table.RawSetString("reason", lua.LString(reason))
		table.RawSetString("proxy_fault", lua.LBool(proxyFault))
		table.RawSetString("retryable", lua.LBool(proxyFault && !c.ctx.streamDelivered()))
	}
	L.Push(table)
}

// markBodyFault reports a body-read failure on a proxied leg. The mark only
// suspects the proxy: the pool re-verifies it before any ban, so an upstream
// that closed the connection costs one recheck, not a ban.
func (c *pluginHTTPClient) markBodyFault(proxyURL string, direct bool, err error) {
	if direct {
		return
	}
	if reason := bodyReadReason(err); reason != "" {
		c.markDead(proxyURL, reason)
	}
}

// isStructuralTransport matches typed network failures, never message
// substrings: DNS resolution, address parsing, TLS identity, refused
// connections. url.Error and net.OpError unwrap to these via errors.As/Is.
func isStructuralTransport(err error) bool {
	return markDeadReason(err) != ""
}

// markDeadReason names the proxy fault for dead-mark reporting. Empty
// means the error carries no proxy blame. Only first-byte failures
// qualify: the proxy owns the leg until headers arrive.
func markDeadReason(err error) string {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "dns_resolution"
	}
	var addr *net.AddrError
	if errors.As(err, &addr) {
		return "address_parse"
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return "tls_certificate_verification"
	}
	var header tls.RecordHeaderError
	if errors.As(err, &header) {
		return "tls_handshake"
	}
	if isConnRefused(err) {
		return "connection_refused"
	}
	if isConnReset(err) {
		return "connection_reset"
	}
	if isBrokenPipe(err) {
		return "broken_pipe"
	}
	if errors.Is(err, io.EOF) {
		return "early_eof"
	}
	return ""
}

// bodyReadReason names the proxy fault behind a failed body read after the
// headers arrived. A clean io.EOF ends a stream and never reaches this
// function as an error; a truncated body surfaces as io.ErrUnexpectedEOF.
func bodyReadReason(err error) string {
	switch {
	case err == nil, errors.Is(err, context.Canceled):
		return ""
	case isConnReset(err):
		return "connection_reset"
	case isBrokenPipe(err):
		return "broken_pipe"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	}
	return ""
}

// isNetworkFailure matches typed network failures: net.Error (including
// timeouts), truncated or early-closed bodies, and every dead-mark reason.
func isNetworkFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		markDeadReason(err) != "" || bodyReadReason(err) != ""
}

func luaTableString(table *lua.LTable, key, def string) string {
	if v := table.RawGetString(key); v != lua.LNil {
		if s, ok := v.(lua.LString); ok {
			return string(s)
		}
	}
	return def
}

func luaTableStringMap(table *lua.LTable, key string) map[string]string {
	out := map[string]string{}
	v := table.RawGetString(key)
	headers, ok := v.(*lua.LTable)
	if !ok {
		return out
	}
	var keys []string
	headers.ForEach(func(k, _ lua.LValue) {
		if ks, ok := k.(lua.LString); ok {
			keys = append(keys, string(ks))
		}
	})
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := headers.RawGetString(k).(lua.LString); ok {
			out[k] = string(s)
		}
	}
	return out
}
