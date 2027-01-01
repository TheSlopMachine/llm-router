package luaplugin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

// HTTP limits.
const (
	defaultHTTPTimeout = 60 * time.Second
	minHTTPTimeout     = pluginspec.HTTPTimeoutMinimum
	maxHTTPTimeout     = pluginspec.HTTPTimeoutMaximum
	defaultMaxBody     = pluginspec.HTTPBodyDefault
	maxMaxBody         = pluginspec.HTTPBodyMaximum
	maxLineBytes       = pluginspec.HTTPLineBytes
	maxParallel        = pluginspec.HTTPParallel
	defaultRedirects   = pluginspec.HTTPRedirects
	directIdleTimeout  = 30 * time.Second
	stickyExitTTL      = 15 * time.Minute
	defaultProxyPark   = 5 * time.Minute
)

var requestOptionNames = []string{
	"headers", "query", "json", "form", "multipart", "body", "bearer", "basic", "base_url",
	"timeout", "stream", "redirects", "cookies", "proxy", "decompress", "max_body",
}

// ssrfGuard checks every hop against the manifest hosts and the public
// address policy, which holds even with hosts = { "*" }.
type ssrfGuard struct {
	allowList netguard.HostAllowList
	resolver  netguard.Resolver
}

func newSSRFGuard(hosts []string) *ssrfGuard {
	return &ssrfGuard{allowList: netguard.NewHostAllowList(hosts), resolver: net.DefaultResolver}
}

func (g *ssrfGuard) checkURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("scheme %q is not allowed: only http and https", parsed.Scheme)
	}
	if err := g.allowList.Check(parsed.Hostname()); err != nil {
		return nil, err
	}
	return parsed, nil
}

// proxyChoice is the parsed proxy request option.
type proxyChoice struct {
	direct    bool
	exit      *proxyExit
	session   string
	countries []string
	fallback  string
}

type multipartPart struct {
	name        string
	value       string
	data        []byte
	hasData     bool
	blob        *blobstore.Blob
	filename    string
	contentType string
}

// requestOptions are the merged options of one request.
type requestOptions struct {
	headers        map[string]string
	query          url.Values
	body           []byte
	bodyBlob       *blobstore.Blob
	multipartParts []multipartPart
	hasBody        bool
	bodyType       string
	bearer         string
	basicUser      string
	basicPass      string
	hasBasic       bool
	baseURL        string
	timeout        time.Duration
	stream         bool
	redirects      int
	cookies        *cookieJar
	proxy          proxyChoice
	decompress     bool
	maxBody        int64
}

func defaultRequestOptions() requestOptions {
	return requestOptions{
		headers:    map[string]string{},
		query:      url.Values{},
		timeout:    defaultHTTPTimeout,
		redirects:  defaultRedirects,
		decompress: true,
		maxBody:    defaultMaxBody,
	}
}

func (options requestOptions) clone() requestOptions {
	copied := options
	copied.headers = map[string]string{}
	for key, value := range options.headers {
		copied.headers[key] = value
	}
	copied.query = url.Values{}
	for key, values := range options.query {
		copied.query[key] = append([]string{}, values...)
	}
	copied.proxy.countries = append([]string{}, options.proxy.countries...)
	return copied
}

// mergeOptions lays a Lua option table over base.
func (inv *invocation) mergeOptions(L *lua.LState, base requestOptions, value lua.LValue, caller string, allowBody bool) requestOptions {
	options := luavalue.CheckOptions(L, value, caller, requestOptionNames...)
	result := base.clone()
	for name, header := range options.StringMap("headers") {
		result.headers[strings.ToLower(name)] = header
	}
	if query := options.TableField("query"); query != nil {
		for name, values := range stdlib.QueryValues(L, query, caller+": query") {
			result.query[name] = values
		}
	}
	bodies := 0
	for _, name := range []string{"json", "form", "multipart", "body"} {
		if options.Has(name) {
			bodies++
		}
	}
	if bodies > 1 {
		L.RaiseError("%s: only one of json, form, multipart and body", caller)
	}
	if bodies > 0 && !allowBody {
		L.RaiseError("%s: default options cannot hold a body", caller)
	}
	switch {
	case options.Has("json"):
		encoded, err := luavalue.Encode(options.Get("json"), luavalue.EncodeOptions{})
		if err != nil {
			options.Fail("json", "%s", err.Error())
		}
		result.body, result.hasBody, result.bodyType = encoded, true, "application/json"
	case options.Has("form"):
		values := stdlib.QueryValues(L, options.TableField("form"), caller+": form")
		result.body, result.hasBody, result.bodyType = []byte(values.Encode()), true, "application/x-www-form-urlencoded"
	case options.Has("multipart"):
		parts, contentType := readMultipartParts(L, inv, options.TableField("multipart"), caller)
		result.multipartParts, result.hasBody, result.bodyType = parts, true, contentType
	case options.Has("body"):
		rawBody := options.Get("body")
		if blob, ok := inv.blobFromValue(L, rawBody); ok {
			result.bodyBlob, result.body, result.hasBody = blob, nil, true
		} else {
			result.body, result.bodyBlob, result.hasBody = []byte(options.String("body", "")), nil, true
		}
	}
	if options.Has("bearer") {
		result.bearer = options.String("bearer", "")
	}
	if basic := options.TableField("basic"); basic != nil {
		credentials := luavalue.CheckOptions(L, basic, caller+": basic", "user", "password")
		result.basicUser = credentials.String("user", "")
		result.basicPass = credentials.String("password", "")
		result.hasBasic = true
	}
	if options.Has("base_url") {
		result.baseURL = options.String("base_url", "")
	}
	result.timeout = options.Duration("timeout", result.timeout, minHTTPTimeout, maxHTTPTimeout)
	result.stream = options.Bool("stream", result.stream)
	result.redirects = options.Integer("redirects", result.redirects, 0, 20)
	if options.Has("cookies") {
		jar, ok := cookieJarFrom(options.Get("cookies"))
		if !ok {
			options.Fail("cookies", "must be a cookie jar from http.cookie_jar")
		}
		result.cookies = jar
	}
	if options.Has("proxy") {
		result.proxy = inv.readProxyChoice(L, options.Get("proxy"), caller)
	}
	result.decompress = options.Bool("decompress", result.decompress)
	result.maxBody = options.Size("max_body", result.maxBody, 1, maxMaxBody)
	return result
}

func (inv *invocation) readProxyChoice(L *lua.LState, value lua.LValue, caller string) proxyChoice {
	switch typed := value.(type) {
	case lua.LBool:
		return proxyChoice{direct: !bool(typed)}
	case *lua.LUserData:
		if exit, ok := typed.Value.(*proxyExit); ok {
			return proxyChoice{exit: exit}
		}
	case *lua.LTable:
		options := luavalue.CheckOptions(L, typed, caller+": proxy", "session", "countries", "fallback")
		choice := proxyChoice{session: options.String("session", ""), countries: options.StringList("countries"), fallback: options.String("fallback", "")}
		for i, country := range choice.countries {
			choice.countries[i] = strings.ToUpper(country)
			if !countryPattern.MatchString(choice.countries[i]) {
				options.Fail("countries", "has an invalid country code %q", country)
			}
		}
		if choice.fallback != "" && choice.fallback != "direct" && choice.fallback != "fail" {
			options.Fail("fallback", "must be \"direct\" or \"fail\"")
		}
		return choice
	}
	L.RaiseError("%s: proxy must be true, false, a table or an exit from ctx.proxies:pick", caller)
	return proxyChoice{}
}

func readMultipartParts(L *lua.LState, inv *invocation, parts *lua.LTable, caller string) ([]multipartPart, string) {
	items := make([]multipartPart, 0, parts.Len())
	for i := 1; i <= parts.Len(); i++ {
		part := luavalue.CheckOptions(L, parts.RawGetInt(i), fmt.Sprintf("%s: multipart[%d]", caller, i), "name", "value", "data", "blob", "filename", "content_type")
		name := part.String("name", "")
		if name == "" {
			part.Fail("name", "is required")
		}
		if part.Has("data") && part.Has("blob") {
			part.Fail("blob", "cannot be set together with data")
		}
		item := multipartPart{
			name:        name,
			value:       part.String("value", ""),
			filename:    part.String("filename", ""),
			contentType: part.String("content_type", ""),
		}
		if part.Has("blob") {
			blob, ok := inv.blobFromValue(L, part.Get("blob"))
			if !ok {
				part.Fail("blob", "must be a blob handle")
			}
			item.blob = blob
			if item.filename == "" {
				item.filename = blob.Filename()
				if item.filename == "" {
					item.filename = path.Base(name)
				}
			}
			if item.contentType == "" {
				item.contentType = blob.MIME()
			}
		} else if part.Has("data") {
			item.hasData = true
			item.data = []byte(part.String("data", ""))
			if item.contentType == "" {
				item.contentType = "application/octet-stream"
			}
		}
		items = append(items, item)
	}
	probe := multipart.NewWriter(io.Discard)
	boundary := probe.Boundary()
	return items, fmt.Sprintf("multipart/form-data; boundary=%s", boundary)
}

func openMultipartStream(ctx context.Context, parts []multipartPart, contentType string) io.ReadCloser {
	boundary := ""
	if idx := strings.Index(contentType, "boundary="); idx >= 0 {
		boundary = contentType[idx+len("boundary="):]
	}
	reader, writer := io.Pipe()
	go func() {
		formWriter := multipart.NewWriter(writer)
		if boundary != "" {
			_ = formWriter.SetBoundary(boundary)
		}
		writeAll := func() error {
			for _, item := range parts {
				if err := ctx.Err(); err != nil {
					return err
				}
				if item.blob != nil {
					header := make(textproto.MIMEHeader)
					disposition := fmt.Sprintf(`form-data; name=%q`, sanitizeHeaderValue(item.name))
					if item.filename != "" {
						disposition += fmt.Sprintf(`; filename=%q`, sanitizeHeaderValue(item.filename))
					}
					header.Set("Content-Disposition", disposition)
					header.Set("Content-Type", item.contentType)
					target, err := formWriter.CreatePart(header)
					if err != nil {
						return err
					}
					source, err := item.blob.Open()
					if err != nil {
						return err
					}
					_, copyErr := io.Copy(target, source)
					closeErr := source.Close()
					if copyErr != nil {
						return copyErr
					}
					if closeErr != nil {
						return closeErr
					}
					continue
				}
				if item.hasData {
					header := make(textproto.MIMEHeader)
					disposition := fmt.Sprintf(`form-data; name=%q`, sanitizeHeaderValue(item.name))
					if item.filename != "" {
						disposition += fmt.Sprintf(`; filename=%q`, sanitizeHeaderValue(item.filename))
					}
					header.Set("Content-Disposition", disposition)
					header.Set("Content-Type", item.contentType)
					target, err := formWriter.CreatePart(header)
					if err != nil {
						return err
					}
					if _, err := target.Write(item.data); err != nil {
						return err
					}
					continue
				}
				if err := formWriter.WriteField(item.name, item.value); err != nil {
					return err
				}
			}
			return formWriter.Close()
		}
		_ = writer.CloseWithError(writeAll())
	}()
	return reader
}

func sanitizeHeaderValue(value string) string {
	return strings.NewReplacer("\r", "", "\n", "", `"`, "'").Replace(value)
}

// httpClient is the Go side of ctx.http, try.http and container:http.
type httpClient struct {
	inv       *invocation
	defaults  requestOptions
	guard     *ssrfGuard
	container *dockerhost.ContainerHTTP
	// exit pins the client to one proxy exit (try.http in an attempt).
	exit      *proxyExit
	transport *clientTransport
}

// clientTransport holds the transports of one call. Derived clients share
// it so their connections close with the call.
type clientTransport struct {
	mutex      sync.Mutex
	direct     *http.Transport
	router     *proxypool.RouterHTTPTransport
	routerKey  string
	explicit   map[string]*http.Transport
	lastExit   string
	lastDirect bool
}

func (inv *invocation) newTransport(guard *ssrfGuard) *clientTransport {
	transport := &clientTransport{explicit: map[string]*http.Transport{}}
	inv.service.wiringMu.RLock()
	directIPv6 := inv.service.directIPv6
	inv.service.wiringMu.RUnlock()
	dial := func(dialContext context.Context, address string, secure bool) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if err := guard.allowList.Check(host); err != nil {
			return nil, err
		}
		network, ipv4Only, err := directIPv6.Network(dialContext)
		if err != nil {
			return nil, err
		}
		ip, err := netguard.ResolvePublic(dialContext, guard.resolver, host, ipv4Only)
		if err != nil {
			return nil, err
		}
		dialer := &net.Dialer{Timeout: 30 * time.Second}
		connection, err := dialer.DialContext(dialContext, network, net.JoinHostPort(ip.String(), port))
		if err != nil || !secure {
			return connection, err
		}
		tlsConnection := tls.Client(connection, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}})
		if err := tlsConnection.HandshakeContext(dialContext); err != nil {
			connection.Close()
			return nil, err
		}
		return tlsConnection, nil
	}
	transport.direct = &http.Transport{
		IdleConnTimeout:    directIdleTimeout,
		DisableCompression: true,
		ForceAttemptHTTP2:  true,
		DialContext: func(dialContext context.Context, _, address string) (net.Conn, error) {
			return dial(dialContext, address, false)
		},
		DialTLSContext: func(dialContext context.Context, _, address string) (net.Conn, error) {
			return dial(dialContext, address, true)
		},
	}
	inv.onClose(func() {
		transport.mutex.Lock()
		defer transport.mutex.Unlock()
		transport.direct.CloseIdleConnections()
		for _, explicit := range transport.explicit {
			explicit.CloseIdleConnections()
		}
	})
	return transport
}

// defaultClient builds ctx.http.
func (inv *invocation) defaultClient() lua.LValue {
	if inv.clientCache != nil {
		return inv.clientCache
	}
	hosts := inv.record.AllowHosts
	guard := newSSRFGuard(hosts)
	client := &httpClient{inv: inv, defaults: defaultRequestOptions(), guard: guard, transport: inv.newTransport(guard)}
	inv.clientCache = client.value()
	return inv.clientCache
}

func (client *httpClient) derive() *httpClient {
	copied := *client
	copied.defaults = client.defaults.clone()
	return &copied
}

const httpClientMetatableKey = "luaplugin.http_client"

func (client *httpClient) value() lua.LValue {
	L := client.inv.sb.L
	userdata := L.NewUserData()
	userdata.Value = client
	metatable, ok := L.G.Registry.RawGetString(httpClientMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := L.NewTable()
		set := func(name string, function func(client *httpClient, L *lua.LState) int) {
			methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
				return function(checkClient(L), L)
			}))
		}
		set("request", func(client *httpClient, L *lua.LState) int {
			return client.luaRequest(L, strings.ToUpper(L.CheckString(2)), L.CheckString(3), L.Get(4))
		})
		for _, method := range []string{"get", "post", "put", "patch", "delete", "head"} {
			verb := strings.ToUpper(method)
			set(method, func(client *httpClient, L *lua.LState) int {
				return client.luaRequest(L, verb, L.CheckString(2), L.Get(3))
			})
		}
		set("with", func(client *httpClient, L *lua.LState) int {
			derived := client.derive()
			derived.defaults = client.inv.mergeOptions(L, client.defaults, L.Get(2), "client:with", false)
			L.Push(derived.value())
			return 1
		})
		set("all", func(client *httpClient, L *lua.LState) int { return client.luaAll(L) })
		set("rotate_proxy", func(client *httpClient, L *lua.LState) int { return client.luaRotateProxy(L) })
		set("websocket", func(client *httpClient, L *lua.LState) int { return client.luaWebSocket(L) })
		metatable.RawSetString("__index", methods)
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(httpClientMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func checkClient(L *lua.LState) *httpClient {
	userdata, ok := L.Get(1).(*lua.LUserData)
	if ok {
		if client, ok := userdata.Value.(*httpClient); ok {
			return client
		}
	}
	L.RaiseError("an HTTP client method needs the client: call it with ':'")
	return nil
}

// prepared is one built request.
type prepared struct {
	request *http.Request
	options requestOptions
}

func (client *httpClient) prepare(L *lua.LState, method, rawURL string, value lua.LValue) prepared {
	options := client.inv.mergeOptions(L, client.defaults, value, "http "+strings.ToLower(method), true)
	target := rawURL
	if client.container != nil {
		if !strings.HasPrefix(rawURL, "/") || strings.HasPrefix(rawURL, "//") {
			L.RaiseError("http: a container client takes a path such as /v1/models, got %q", rawURL)
		}
		target = client.container.BaseURL + rawURL
	} else {
		if options.baseURL != "" && !strings.Contains(rawURL, "://") {
			target = strings.TrimRight(options.baseURL, "/") + "/" + strings.TrimLeft(rawURL, "/")
		}
		if _, err := client.guard.checkURL(target); err != nil {
			L.RaiseError("http: request blocked: %s", err.Error())
		}
	}
	parsed, err := url.Parse(target)
	if err != nil {
		L.RaiseError("http: invalid url %q: %s", target, err.Error())
	}
	if len(options.query) > 0 {
		query := parsed.Query()
		for name, values := range options.query {
			query[name] = values
		}
		parsed.RawQuery = query.Encode()
	}
	var body io.Reader
	if options.hasBody {
		switch {
		case options.bodyBlob != nil:
			opened, openErr := options.bodyBlob.Open()
			if openErr != nil {
				L.RaiseError("http: %s", openErr.Error())
			}
			body = opened
		case options.multipartParts != nil:
			body = openMultipartStream(client.inv.ctx, options.multipartParts, options.bodyType)
		default:
			body = bytes.NewReader(options.body)
		}
	}
	request, err := http.NewRequestWithContext(client.inv.ctx, method, parsed.String(), body)
	if err != nil {
		if closer, ok := body.(io.Closer); ok {
			_ = closer.Close()
		}
		L.RaiseError("http: %s", err.Error())
	}
	if options.hasBody {
		switch {
		case options.bodyBlob != nil:
			blob := options.bodyBlob
			request.ContentLength = blob.Size()
			request.GetBody = func() (io.ReadCloser, error) { return blob.Open() }
			if options.headers["content-type"] == "" && blob.MIME() != "" {
				request.Header.Set("Content-Type", blob.MIME())
			}
		case options.multipartParts != nil:
			parts := options.multipartParts
			contentType := options.bodyType
			request.GetBody = func() (io.ReadCloser, error) {
				return openMultipartStream(client.inv.ctx, parts, contentType), nil
			}
			if options.bodyType != "" {
				request.Header.Set("Content-Type", options.bodyType)
			}
		default:
			payload := options.body
			request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil }
			if options.bodyType != "" {
				request.Header.Set("Content-Type", options.bodyType)
			}
		}
	}
	for name, value := range options.headers {
		if name == "host" {
			if client.container != nil {
				L.RaiseError("http: a container client takes no Host header")
			}
			if err := client.guard.allowList.Check(strings.TrimSpace(value)); err != nil {
				L.RaiseError("http: Host header blocked: %s", err.Error())
			}
			request.Host = strings.TrimSpace(value)
			continue
		}
		request.Header.Set(name, value)
	}
	if options.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+options.bearer)
	}
	if options.hasBasic {
		request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(options.basicUser+":"+options.basicPass)))
	}
	if options.decompress && request.Header.Get("Accept-Encoding") == "" {
		request.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	}
	if options.cookies != nil {
		options.cookies.apply(request)
	}
	return prepared{request: request, options: options}
}

// roundTripper picks the transport of a request.
func (client *httpClient) roundTripper(options requestOptions) (http.RoundTripper, string, error) {
	if client.container != nil {
		return client.container.Client.Transport, "", nil
	}
	if mock := client.inv.service.mockTransport(); mock != nil {
		return mock, "", nil
	}
	exit := client.exit
	if options.proxy.exit != nil {
		exit = options.proxy.exit
	}
	transport := client.transport
	if exit != nil {
		transport.mutex.Lock()
		defer transport.mutex.Unlock()
		if existing, ok := transport.explicit[exit.url]; ok {
			return existing, exit.url, nil
		}
		created, err := proxypool.TransportFor(exit.url, 30*time.Second)
		if err != nil {
			return nil, exit.url, err
		}
		created.DisableCompression = true
		transport.explicit[exit.url] = created
		return created, exit.url, nil
	}
	inv := client.inv
	inv.service.wiringMu.RLock()
	proxyService := inv.service.proxyService
	inv.service.wiringMu.RUnlock()
	if options.proxy.direct || proxyService == nil || inv.provider == nil || inv.provider.Proxy == nil || inv.instance == nil {
		return transport.direct, "", nil
	}
	stickyKey := ""
	switch {
	case options.proxy.session != "":
		stickyKey = "lua:" + inv.instance.ID + ":" + options.proxy.session
	case inv.session != nil && inv.session.ID != "":
		stickyKey = "lua:" + inv.instance.ID + ":" + inv.session.ID
	}
	routeKey := stickyKey + "\x00" + strings.Join(options.proxy.countries, ",") + "\x00" + options.proxy.fallback
	transport.mutex.Lock()
	defer transport.mutex.Unlock()
	if transport.router != nil && transport.routerKey == routeKey {
		return transport.router, "", nil
	}
	direct := inv.provider.Proxy.DirectFallback
	auto := inv.provider.Proxy.AutoPool
	transport.router = proxyService.NewHTTPTransport(proxypool.HTTPTransportOptions{
		ProviderID:      inv.instance.ID,
		PluginID:        inv.record.ID,
		TypeKey:         inv.providerKey,
		DirectTransport: transport.direct,
		Overrides: proxypool.ProxyRouteOverrides{
			DefaultCountries:    inv.provider.Proxy.Countries,
			Countries:           options.proxy.countries,
			Fallback:            options.proxy.fallback,
			AllowDirectFallback: &direct,
			AllowAutoPool:       &auto,
			StickyKey:           stickyKey,
			StickyTTL:           stickyExitTTL,
			AllowList:           client.guard.allowList,
			HasAllowList:        true,
			DialTimeout:         30 * time.Second,
		},
		OnResolved: func(proxyURL string) {
			transport.mutex.Lock()
			transport.lastExit = proxyURL
			transport.lastDirect = proxyURL == ""
			transport.mutex.Unlock()
		},
	})
	transport.routerKey = routeKey
	return transport.router, "", nil
}

func (client *httpClient) httpClientFor(options requestOptions, roundTripper http.RoundTripper) *http.Client {
	redirects := options.redirects
	guard := client.guard
	container := client.container != nil
	return &http.Client{
		Transport: roundTripper,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) > redirects {
				return fmt.Errorf("stopped after %d redirects", redirects)
			}
			if redirects == 0 {
				return http.ErrUseLastResponse
			}
			if container {
				return errors.New("a container client does not follow redirects")
			}
			if _, err := guard.checkURL(request.URL.String()); err != nil {
				return err
			}
			if options.cookies != nil {
				options.cookies.apply(request)
			}
			return nil
		},
	}
}

// send runs one prepared request. It never touches the Lua state, so
// client:all can run it on several goroutines.
func (client *httpClient) send(item prepared) (*http.Response, string, bool, time.Duration, error) {
	roundTripper, exitURL, err := client.roundTripper(item.options)
	if err != nil {
		return nil, exitURL, false, 0, err
	}
	httpClient := client.httpClientFor(item.options, roundTripper)
	requestContext, cancel := context.WithTimeout(item.request.Context(), item.options.timeout)
	request := item.request.WithContext(requestContext)
	started := time.Now()
	response, err := httpClient.Do(request)
	elapsed := time.Since(started)
	direct := exitURL == "" && client.container == nil
	if exitURL == "" && client.transport != nil {
		client.transport.mutex.Lock()
		if client.transport.router != nil && roundTripper == client.transport.router {
			exitURL = client.transport.lastExit
			direct = client.transport.lastDirect
		}
		client.transport.mutex.Unlock()
	}
	if err != nil {
		cancel()
		if exitURL != "" {
			if reason := markDeadReason(err); reason != "" {
				client.inv.reportProxyFault(exitURL, reason)
			}
		}
		return nil, exitURL, direct, elapsed, err
	}
	response.Body = &cancelOnClose{ReadCloser: response.Body, cancel: cancel}
	if item.options.cookies != nil {
		item.options.cookies.store(response)
	}
	return response, exitURL, direct, elapsed, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body *cancelOnClose) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()
	return err
}

func (inv *invocation) reportProxyFault(exitURL, reason string) {
	inv.service.wiringMu.RLock()
	markDead := inv.service.markDead
	inv.service.wiringMu.RUnlock()
	if markDead != nil {
		markDead(exitURL, reason)
	}
}

func (client *httpClient) luaRequest(L *lua.LState, method, rawURL string, options lua.LValue) int {
	item := client.prepare(L, method, rawURL, options)
	response, exitURL, direct, elapsed, err := client.send(item)
	if err != nil {
		luaerror.Raise(L, client.transportError(err, direct))
	}
	result, err := client.inv.newResponse(response, item.options, exitURL, elapsed)
	if err != nil {
		luaerror.Raise(L, client.transportError(err, direct))
	}
	result.hold()
	if !item.options.stream {
		if err := result.buffer(L); err != nil {
			luaerror.Raise(L, client.transportError(err, direct))
		}
	}
	L.Push(result.value(L))
	return 1
}

// transportError builds the error a network failure raises.
func (client *httpClient) transportError(err error, direct bool) *luaerror.Error {
	if client.inv.ctx.Err() != nil {
		if errors.Is(client.inv.ctx.Err(), context.DeadlineExceeded) {
			return luaerror.New(luaerror.CodeTimeout, "the call ran out of time")
		}
		return luaerror.Cancelled()
	}
	if fault, ok := dockerhost.AsFault(err); ok {
		return dockerError(fault)
	}
	transport := &luaerror.Error{Code: luaerror.CodeUpstream, Status: 502, Source: luaerror.SourceTransport, Message: err.Error()}
	switch {
	case errors.Is(err, proxypoollib.ErrNoProxy):
		transport.Source, transport.Reason, transport.Status, transport.Code = luaerror.SourceProxy, "no_match", 503, luaerror.CodeUnavailable
		return transport
	case errors.Is(err, apierrors.ErrAutoProxyPoolRejected):
		transport.Source, transport.Reason, transport.Status, transport.Code = luaerror.SourceProxy, "auto_pool_rejected", 503, luaerror.CodeUnavailable
		return transport
	case errors.Is(err, proxypoollib.ErrProxyDisabled):
		transport.Source, transport.Reason, transport.Status, transport.Code = luaerror.SourceProxy, "disabled", 503, luaerror.CodeUnavailable
		return transport
	case errors.Is(err, proxypoollib.ErrProxyTimeout):
		transport.Source, transport.Reason, transport.Status, transport.Code = luaerror.SourceProxy, "timeout", 503, luaerror.CodeUnavailable
		return transport
	case errors.Is(err, proxypoollib.ErrTargetBlocked):
		transport.Reason = "target_blocked"
		return transport
	case errors.Is(err, errBodyTooLarge):
		transport.Reason = "body_too_large"
		return transport
	case errors.Is(err, context.DeadlineExceeded):
		transport.Reason, transport.Code, transport.Status = "timeout", luaerror.CodeTimeout, 504
	default:
		transport.Reason = markDeadReason(err)
		if transport.Reason == "" {
			transport.Reason = bodyReadReason(err)
		}
		if transport.Reason == "" {
			transport.Reason = "network"
		}
	}
	transport.ProxyFault = !direct
	transport.Retryable = !client.inv.replyStarted()
	return transport
}

func (inv *invocation) replyStarted() bool {
	return inv.reply != nil && inv.reply.started()
}

func (inv *invocation) discardReply() {
	if inv.reply != nil {
		inv.reply.discard()
	}
}

func (client *httpClient) luaAll(L *lua.LState) int {
	requests := L.CheckTable(2)
	count := requests.Len()
	items := make([]prepared, count)
	for i := 1; i <= count; i++ {
		entry := luavalue.CheckOptions(L, requests.RawGetInt(i), fmt.Sprintf("client:all[%d]", i), "method", "url", "options")
		items[i-1] = client.prepare(L, strings.ToUpper(entry.String("method", "GET")), entry.String("url", ""), entry.Get("options"))
	}
	type outcome struct {
		response *httpResponse
		err      error
		direct   bool
	}
	outcomes := make([]outcome, count)
	semaphore := make(chan struct{}, maxParallel)
	var group sync.WaitGroup
	for index := range items {
		group.Add(1)
		semaphore <- struct{}{}
		go func(index int) {
			defer group.Done()
			defer func() { <-semaphore }()
			item := items[index]
			response, exitURL, direct, elapsed, err := client.send(item)
			if err != nil {
				outcomes[index] = outcome{err: err, direct: direct}
				return
			}
			result, err := client.inv.newResponse(response, item.options, exitURL, elapsed)
			if err == nil && !item.options.stream {
				err = result.readAll()
			}
			outcomes[index] = outcome{response: result, err: err, direct: direct}
		}(index)
	}
	group.Wait()
	for _, result := range outcomes {
		if result.response != nil {
			result.response.hold()
		}
	}
	results := L.CreateTable(count, 0)
	for index, result := range outcomes {
		if result.err != nil {
			results.RawSetInt(index+1, luaerror.Value(L, client.transportError(result.err, result.direct)))
			continue
		}
		if err := result.response.charge(L); err != nil {
			results.RawSetInt(index+1, luaerror.Value(L, client.transportError(err, result.direct)))
			continue
		}
		results.RawSetInt(index+1, result.response.value(L))
	}
	L.Push(results)
	return 1
}

func (client *httpClient) luaRotateProxy(L *lua.LState) int {
	cooldown := defaultProxyPark
	if L.GetTop() >= 2 && L.Get(2) != lua.LNil {
		parsed, err := luavalue.DurationValue(L.Get(2))
		if err != nil || parsed < time.Second || parsed > 24*time.Hour {
			L.ArgError(2, "cooldown must be a duration from 1s to 1d")
		}
		cooldown = parsed
	}
	transport := client.transport
	if transport == nil {
		L.Push(lua.LFalse)
		return 1
	}
	transport.mutex.Lock()
	last := transport.lastExit
	router := transport.router
	transport.mutex.Unlock()
	if last == "" || router == nil {
		L.Push(lua.LFalse)
		return 1
	}
	router.AddAvoid(last, cooldown)
	L.Push(lua.LTrue)
	return 1
}
