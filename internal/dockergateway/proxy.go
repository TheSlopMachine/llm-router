// Package dockergateway is the program the router runs in one gateway
// container per plugin. Plugin containers sit on internal networks with no
// route out. The gateway joins those networks and one egress bridge. Its
// proxy forwards HTTP and CONNECT traffic only to the plugin @allow_host
// list, dialing public addresses only. Its relay command bridges stdin and
// stdout to one container port for route-less dials from the router.
package dockergateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

// Environment variables the router sets on the gateway container.
const (
	EnvironmentAllowHosts = "LLMR_ALLOW_HOSTS"
	EnvironmentProxyToken = "LLMR_PROXY_TOKEN"
	EnvironmentListen     = "LLMR_LISTEN"
)

// ProxyUser is the user name of the proxy credentials.
const ProxyUser = "llmr"

// DefaultListen is the proxy address inside the gateway container.
const DefaultListen = ":3128"

// Proxy bounds and timeouts.
const (
	dialTimeout       = 15 * time.Second
	readHeaderTimeout = 30 * time.Second
	maxHeaderBytes    = 64 << 10
	maxHeaderCount    = 256
)

var (
	errHeaderTooLarge    = errors.New("request headers exceed limit")
	errTooManyHeaders    = errors.New("too many headers")
	errMalformedHTTP     = errors.New("malformed HTTP message")
	errMalformedChunked  = errors.New("malformed chunked body")
	errInvalidContentLen = errors.New("invalid Content-Length header")
)

// Event is one JSON line the gateway writes to stdout. The router reads
// gateway logs and turns blocked hosts into events.
type Event struct {
	Event  string `json:"event"`
	Host   string `json:"host"`
	Reason string `json:"reason"`
}

// EventEgressBlocked names a refused destination.
const EventEgressBlocked = "egress_blocked"

type headerField struct {
	name  string
	value string
}

// Proxy is the allow-list forward proxy.
type Proxy struct {
	allowList netguard.HostAllowList
	token     string
	resolver  netguard.Resolver
	output    io.Writer
	outputMu  sync.Mutex
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	uplink    *UplinkServer
}

// NewProxy builds a proxy. token is the password of the ProxyUser
// credentials every request must carry.
func NewProxy(allowHosts []string, token string, output io.Writer) *Proxy {
	proxy := &Proxy{
		allowList: netguard.NewHostAllowList(allowHosts),
		token:     token,
		resolver:  net.DefaultResolver,
		output:    output,
	}
	proxy.dial = proxy.dialAllowed
	return proxy
}

// emit writes one event line. Write failures are ignored: stdout is the
// container log and has no other reader.
func (proxy *Proxy) emit(event Event) {
	line := make([]byte, 0, 96)
	line = append(line, `{"event":`...)
	line = appendJSONString(line, event.Event)
	line = append(line, `,"host":`...)
	line = appendJSONString(line, event.Host)
	line = append(line, `,"reason":`...)
	line = appendJSONString(line, event.Reason)
	line = append(line, "}\n"...)
	proxy.outputMu.Lock()
	defer proxy.outputMu.Unlock()
	_, _ = proxy.output.Write(line)
}

func appendJSONString(destination []byte, value string) []byte {
	destination = append(destination, '"')
	for index := 0; index < len(value); index++ {
		character := value[index]
		switch character {
		case '"', '\\':
			destination = append(destination, '\\', character)
		case '\b':
			destination = append(destination, '\\', 'b')
		case '\f':
			destination = append(destination, '\\', 'f')
		case '\n':
			destination = append(destination, '\\', 'n')
		case '\r':
			destination = append(destination, '\\', 'r')
		case '\t':
			destination = append(destination, '\\', 't')
		default:
			if character < 0x20 {
				const hexDigits = "0123456789abcdef"
				destination = append(destination, '\\', 'u', '0', '0', hexDigits[character>>4], hexDigits[character&0x0f])
			} else {
				destination = append(destination, character)
			}
		}
	}
	return append(destination, '"')
}

func (proxy *Proxy) emitEgressBlocked(event Event) {
	if proxy.uplink != nil {
		proxy.uplink.EmitEvent(event)
		return
	}
	proxy.emit(event)
}

// dialAllowed checks the host against the allow-list, resolves it to a
// public address and dials that address.
func (proxy *Proxy) dialAllowed(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if err := proxy.allowList.Check(host); err != nil {
		proxy.emitEgressBlocked(Event{Event: EventEgressBlocked, Host: host, Reason: blockReason(err)})
		return nil, err
	}
	ip, err := netguard.ResolvePublic(ctx, proxy.resolver, host, false)
	if err != nil {
		proxy.emitEgressBlocked(Event{Event: EventEgressBlocked, Host: host, Reason: blockReason(err)})
		return nil, err
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
}

// ServeWithUplink runs the proxy listener, the internal netns tunnel listener,
// and the yamux uplink server until ctx ends.
func (proxy *Proxy) ServeWithUplink(ctx context.Context, proxyListen, tunnelListen, uplinkSocket string) error {
	if tunnelListen == "" {
		tunnelListen = DefaultTunnelListen
	}
	proxy.uplink = NewUplinkServer(proxy)
	proxy.dial = func(dialCtx context.Context, _ string, address string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			return nil, fmt.Errorf("invalid port %q", portStr)
		}
		return proxy.dialRoute(dialCtx, "", host, port)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 3)
	go func() { errCh <- proxy.uplink.Serve(ctx, uplinkSocket) }()
	go func() { errCh <- proxy.serveTunnel(ctx, tunnelListen) }()
	go func() { errCh <- proxy.Serve(ctx, proxyListen) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		cancel()
		return err
	}
}

func (proxy *Proxy) serveTunnel(ctx context.Context, address string) error {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen tunnel %s: %w", address, err)
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go proxy.handleTunnelConn(ctx, conn)
	}
}

func (proxy *Proxy) handleTunnelConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	// A peer that never sends its header would hold the goroutine forever.
	_ = conn.SetReadDeadline(time.Now().Add(readHeaderTimeout))
	reader := bufio.NewReader(conn)
	var hdr StreamHeader
	if err := ReadFrame(reader, &hdr); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if subtle.ConstantTimeCompare([]byte(hdr.Token), []byte(proxy.token)) != 1 {
		_ = WriteFrame(conn, DialReply{OK: false, Error: "unauthorized"})
		return
	}
	if hdr.Kind != StreamKindTCP {
		_ = WriteFrame(conn, DialReply{OK: false, Error: "unsupported tunnel kind"})
		return
	}
	upstream, err := proxy.dialRoute(ctx, hdr.RouteKey, hdr.Host, hdr.Port)
	if err != nil {
		_ = WriteFrame(conn, DialReply{OK: false, Error: err.Error()})
		return
	}
	defer upstream.Close()
	if err := WriteFrame(conn, DialReply{OK: true}); err != nil {
		return
	}
	if buffered := reader.Buffered(); buffered > 0 {
		pending := make([]byte, buffered)
		if _, err := io.ReadFull(reader, pending); err != nil {
			return
		}
		if _, err := upstream.Write(pending); err != nil {
			return
		}
	}
	Pipe(conn, upstream)
}

func (proxy *Proxy) dialRoute(ctx context.Context, routeKey, host string, port int) (net.Conn, error) {
	if err := proxy.allowList.Check(host); err != nil {
		proxy.emitEgressBlocked(Event{Event: EventEgressBlocked, Host: host, Reason: blockReason(err)})
		return nil, err
	}
	if proxy.uplink != nil {
		if mode, ok := proxy.uplink.RouteMode(routeKey); ok && mode == RouteModeDirect {
			return proxy.dialAllowed(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		}
		sess, err := proxy.uplink.WaitSession(ctx, 3*time.Second)
		if err != nil {
			return nil, err
		}
		stream, err := sess.Open()
		if err != nil {
			return nil, err
		}
		_ = stream.SetDeadline(time.Now().Add(dialTimeout))
		if err := WriteFrame(stream, StreamHeader{
			Kind:     StreamKindTCP,
			RouteKey: routeKey,
			Host:     host,
			Port:     port,
		}); err != nil {
			stream.Close()
			return nil, err
		}
		reader := bufio.NewReader(stream)
		var reply DialReply
		if err := ReadFrame(reader, &reply); err != nil {
			stream.Close()
			return nil, err
		}
		if !reply.OK {
			stream.Close()
			return nil, errors.New(reply.Error)
		}
		_ = stream.SetDeadline(time.Time{})
		if reader.Buffered() > 0 {
			return &bufferedGatewayConnProxy{Conn: stream, reader: reader}, nil
		}
		return stream, nil
	}
	return proxy.dialAllowed(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
}

type bufferedGatewayConnProxy struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedGatewayConnProxy) Read(p []byte) (int, error) {
	if c.reader != nil {
		if c.reader.Buffered() > 0 {
			return c.reader.Read(p)
		}
		c.reader = nil
	}
	return c.Conn.Read(p)
}

func blockReason(err error) string {
	switch {
	case errors.Is(err, netguard.ErrHostNotAllowed):
		return "not_allowed"
	case errors.Is(err, netguard.ErrBlockedAddress):
		return "not_public"
	default:
		return "resolve_failed"
	}
}

// authorized checks the Proxy-Authorization header.
func (proxy *Proxy) authorized(headers []headerField) bool {
	header := firstHeaderValue(headers, "Proxy-Authorization")
	scheme, encoded, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return false
	}
	user, password, found := strings.Cut(string(decoded), ":")
	return found && user == ProxyUser && subtle.ConstantTimeCompare([]byte(password), []byte(proxy.token)) == 1
}

// defaultHopHeaders are connection-scoped headers a proxy never forwards.
var defaultHopHeaders = map[string]bool{
	"connection":          true,
	"proxy-connection":    true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
}

// Serve runs the proxy on address until ctx ends.
func (proxy *Proxy) Serve(ctx context.Context, address string) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen %s: %w", address, err)
	}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go proxy.handleConnection(ctx, connection)
	}
}

func (proxy *Proxy) handleConnection(ctx context.Context, connection net.Conn) {
	defer connection.Close()

	_ = connection.SetReadDeadline(time.Now().Add(readHeaderTimeout))
	reader := bufio.NewReader(connection)

	method, target, headers, err := readRequestHeaders(reader)
	if err != nil {
		switch {
		case errors.Is(err, io.EOF):
			return
		case errors.Is(err, errHeaderTooLarge), errors.Is(err, errTooManyHeaders):
			writeErrorResponse(connection, 431, "Request Header Fields Too Large", err.Error(), nil)
		default:
			writeErrorResponse(connection, 400, "Bad Request", "malformed HTTP request", nil)
		}
		return
	}

	if !proxy.authorized(headers) {
		writeErrorResponse(connection, 407, "Proxy Authentication Required", "proxy authentication required", []headerField{
			{name: "Proxy-Authenticate", value: `Basic realm="llm-router"`},
		})
		return
	}

	// Clear the header deadline before entering long-lived tunnels or body streams.
	_ = connection.SetReadDeadline(time.Time{})

	if method == "CONNECT" {
		proxy.serveConnect(ctx, connection, reader, target)
		return
	}
	proxy.serveHTTP(ctx, connection, reader, method, target, headers)
}

func (proxy *Proxy) serveConnect(ctx context.Context, connection net.Conn, reader *bufio.Reader, target string) {
	if _, _, err := net.SplitHostPort(target); err != nil {
		writeErrorResponse(connection, 400, "Bad Request", "CONNECT target must be host:port", nil)
		return
	}
	upstream, err := proxy.dial(ctx, "tcp", target)
	if err != nil {
		writeErrorResponse(connection, 403, "Forbidden", "destination refused: "+err.Error(), nil)
		return
	}
	if _, err := io.WriteString(connection, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		upstream.Close()
		return
	}
	if buffered := reader.Buffered(); buffered > 0 {
		pending := make([]byte, buffered)
		if _, err := io.ReadFull(reader, pending); err != nil {
			upstream.Close()
			return
		}
		if _, err := upstream.Write(pending); err != nil {
			upstream.Close()
			return
		}
	}
	Pipe(connection, upstream)
}

func (proxy *Proxy) serveHTTP(ctx context.Context, connection net.Conn, reader *bufio.Reader, method, target string, headers []headerField) {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.Hostname() == "" {
		writeErrorResponse(connection, 400, "Bad Request", "only absolute http:// requests and CONNECT are supported", nil)
		return
	}
	requestURI := parsed.RequestURI()
	if strings.ContainsAny(method, "\r\n") || strings.ContainsAny(requestURI, "\r\n") {
		writeErrorResponse(connection, 400, "Bad Request", "invalid request target", nil)
		return
	}
	requestChunked := hasChunkedEncoding(headers)
	requestContentLength, hasRequestLength, err := parseContentLength(headers)
	if err != nil || (requestChunked && hasRequestLength) {
		writeErrorResponse(connection, 400, "Bad Request", "invalid request framing headers", nil)
		return
	}

	port := parsed.Port()
	if port == "" {
		port = "80"
	}
	upstream, err := proxy.dial(ctx, "tcp", net.JoinHostPort(parsed.Hostname(), port))
	if err != nil {
		writeErrorResponse(connection, 502, "Bad Gateway", "upstream request failed: "+err.Error(), nil)
		return
	}
	defer upstream.Close()

	expectContinue := strings.Contains(strings.ToLower(firstHeaderValue(headers, "Expect")), "100-continue")
	hostHeader := firstHeaderValue(headers, "Host")
	if hostHeader == "" {
		hostHeader = parsed.Host
	}

	var outgoing bytes.Buffer
	outgoing.WriteString(method)
	outgoing.WriteByte(' ')
	outgoing.WriteString(requestURI)
	outgoing.WriteString(" HTTP/1.1\r\nHost: ")
	outgoing.WriteString(hostHeader)
	outgoing.WriteString("\r\n")

	dropSet := buildHopDropSet(headers, requestChunked, hasRequestLength)
	for _, field := range headers {
		lowerName := strings.ToLower(field.name)
		if lowerName == "host" || (expectContinue && lowerName == "expect") || dropSet[lowerName] {
			continue
		}
		outgoing.WriteString(field.name)
		outgoing.WriteString(": ")
		outgoing.WriteString(field.value)
		outgoing.WriteString("\r\n")
	}
	outgoing.WriteString("Connection: close\r\n\r\n")

	if _, err := upstream.Write(outgoing.Bytes()); err != nil {
		writeErrorResponse(connection, 502, "Bad Gateway", "upstream request failed: "+err.Error(), nil)
		return
	}

	if expectContinue {
		if _, err := io.WriteString(connection, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
			return
		}
	}

	if requestChunked {
		if err := copyChunked(upstream, reader); err != nil {
			return
		}
	} else if hasRequestLength && requestContentLength > 0 {
		if _, err := io.CopyN(upstream, reader, requestContentLength); err != nil {
			return
		}
	}

	upstreamReader := bufio.NewReader(upstream)
	var statusLine string
	var statusCode int
	var responseHeaders []headerField
	for {
		statusLine, statusCode, responseHeaders, err = readResponseHeaders(upstreamReader)
		if err != nil {
			writeErrorResponse(connection, 502, "Bad Gateway", "upstream request failed: "+err.Error(), nil)
			return
		}
		if statusCode >= 100 && statusCode < 200 && statusCode != 101 {
			continue
		}
		break
	}

	responseChunked := hasChunkedEncoding(responseHeaders)
	responseContentLength, hasResponseLength, err := parseContentLength(responseHeaders)
	if err != nil || (responseChunked && hasResponseLength) {
		writeErrorResponse(connection, 502, "Bad Gateway", "upstream request failed: invalid response framing", nil)
		return
	}

	var responseHead bytes.Buffer
	responseHead.WriteString(statusLine)
	responseHead.WriteString("\r\n")
	responseDropSet := buildHopDropSet(responseHeaders, responseChunked, hasResponseLength)
	for _, field := range responseHeaders {
		if responseDropSet[strings.ToLower(field.name)] {
			continue
		}
		responseHead.WriteString(field.name)
		responseHead.WriteString(": ")
		responseHead.WriteString(field.value)
		responseHead.WriteString("\r\n")
	}
	responseHead.WriteString("Connection: close\r\n\r\n")

	if _, err := connection.Write(responseHead.Bytes()); err != nil {
		return
	}

	if strings.EqualFold(method, "HEAD") || statusCode == 204 || statusCode == 304 || (statusCode >= 100 && statusCode < 200) {
		return
	}
	if responseChunked {
		_ = copyChunked(connection, upstreamReader)
		return
	}
	if hasResponseLength {
		_, _ = io.CopyN(connection, upstreamReader, responseContentLength)
		return
	}
	_, _ = io.Copy(connection, upstreamReader)
}

func readRequestHeaders(reader *bufio.Reader) (string, string, []headerField, error) {
	remaining := maxHeaderBytes
	var requestLine string
	for {
		line, err := readHeaderLine(reader, &remaining)
		if err != nil {
			return "", "", nil, err
		}
		if line != "" {
			requestLine = line
			break
		}
	}

	firstSpace := strings.IndexByte(requestLine, ' ')
	if firstSpace <= 0 {
		return "", "", nil, errMalformedHTTP
	}
	method := requestLine[:firstSpace]
	rest := requestLine[firstSpace+1:]
	secondSpace := strings.IndexByte(rest, ' ')
	if secondSpace <= 0 {
		return "", "", nil, errMalformedHTTP
	}
	target := rest[:secondSpace]
	version := rest[secondSpace+1:]
	if !strings.HasPrefix(version, "HTTP/1.") || strings.ContainsAny(target, " \t\r\n") || !isValidToken(method) {
		return "", "", nil, errMalformedHTTP
	}

	headers, err := readHeaderList(reader, &remaining)
	if err != nil {
		return "", "", nil, err
	}
	return method, target, headers, nil
}

func readResponseHeaders(reader *bufio.Reader) (string, int, []headerField, error) {
	remaining := maxHeaderBytes
	statusLine, err := readHeaderLine(reader, &remaining)
	if err != nil {
		return "", 0, nil, err
	}
	firstSpace := strings.IndexByte(statusLine, ' ')
	if firstSpace <= 0 || !strings.HasPrefix(statusLine[:firstSpace], "HTTP/1.") {
		return "", 0, nil, errMalformedHTTP
	}
	rest := statusLine[firstSpace+1:]
	codeText := rest
	if secondSpace := strings.IndexByte(rest, ' '); secondSpace >= 0 {
		codeText = rest[:secondSpace]
	}
	if len(codeText) != 3 {
		return "", 0, nil, errMalformedHTTP
	}
	statusCode, err := strconv.Atoi(codeText)
	if err != nil || statusCode < 100 || statusCode > 999 {
		return "", 0, nil, errMalformedHTTP
	}
	headers, err := readHeaderList(reader, &remaining)
	if err != nil {
		return "", 0, nil, err
	}
	return statusLine, statusCode, headers, nil
}

func readHeaderList(reader *bufio.Reader, remaining *int) ([]headerField, error) {
	var headers []headerField
	for {
		line, err := readHeaderLine(reader, remaining)
		if err != nil {
			return nil, err
		}
		if line == "" {
			return headers, nil
		}
		if len(headers) >= maxHeaderCount {
			return nil, errTooManyHeaders
		}
		name, value, found := strings.Cut(line, ":")
		if !found || !isValidToken(name) || strings.ContainsAny(value, "\r\n") {
			return nil, errMalformedHTTP
		}
		headers = append(headers, headerField{
			name:  name,
			value: strings.Trim(value, " \t"),
		})
	}
}

func readHeaderLine(reader *bufio.Reader, remaining *int) (string, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		*remaining -= len(fragment)
		if *remaining < 0 {
			return "", errHeaderTooLarge
		}
		if err == nil {
			if len(line) == 0 {
				return trimLineEnding(string(fragment)), nil
			}
			line = append(line, fragment...)
			return trimLineEnding(string(line)), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, fragment...)
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(line) == 0 && len(fragment) == 0 {
				return "", io.EOF
			}
			return "", errMalformedHTTP
		}
		return "", err
	}
}

func trimLineEnding(line string) string {
	line = strings.TrimSuffix(line, "\n")
	return strings.TrimSuffix(line, "\r")
}

func isValidToken(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if character <= ' ' || character >= 0x7f || strings.IndexByte(`()<>@,;:\"/[]?={}`, character) >= 0 {
			return false
		}
	}
	return true
}

func firstHeaderValue(headers []headerField, name string) string {
	for _, field := range headers {
		if strings.EqualFold(field.name, name) {
			return field.value
		}
	}
	return ""
}

func buildHopDropSet(headers []headerField, keepTransferEncoding, keepContentLength bool) map[string]bool {
	dropSet := make(map[string]bool, len(defaultHopHeaders))
	for name := range defaultHopHeaders {
		dropSet[name] = true
	}
	for _, field := range headers {
		if !strings.EqualFold(field.name, "Connection") && !strings.EqualFold(field.name, "Proxy-Connection") {
			continue
		}
		for _, token := range strings.Split(field.value, ",") {
			token = strings.ToLower(strings.TrimSpace(token))
			if token != "" {
				dropSet[token] = true
			}
		}
	}
	if keepTransferEncoding {
		delete(dropSet, "transfer-encoding")
	}
	if keepContentLength {
		delete(dropSet, "content-length")
	}
	return dropSet
}

func hasChunkedEncoding(headers []headerField) bool {
	for _, field := range headers {
		if !strings.EqualFold(field.name, "Transfer-Encoding") {
			continue
		}
		for _, part := range strings.Split(field.value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "chunked") {
				return true
			}
		}
	}
	return false
}

func parseContentLength(headers []headerField) (int64, bool, error) {
	var seen bool
	var parsedLength int64
	for _, field := range headers {
		if !strings.EqualFold(field.name, "Content-Length") {
			continue
		}
		if field.value == "" {
			return 0, false, errInvalidContentLen
		}
		for index := 0; index < len(field.value); index++ {
			if field.value[index] < '0' || field.value[index] > '9' {
				return 0, false, errInvalidContentLen
			}
		}
		value, err := strconv.ParseInt(field.value, 10, 64)
		if err != nil || value < 0 {
			return 0, false, errInvalidContentLen
		}
		if seen && value != parsedLength {
			return 0, false, errInvalidContentLen
		}
		parsedLength = value
		seen = true
	}
	return parsedLength, seen, nil
}

func readChunkLine(source *bufio.Reader, remaining *int) (string, error) {
	line, err := readHeaderLine(source, remaining)
	if err != nil {
		if errors.Is(err, errHeaderTooLarge) {
			return "", err
		}
		return "", errMalformedChunked
	}
	return line, nil
}

func copyChunked(destination io.Writer, source *bufio.Reader) error {
	for {
		lineBudget := maxHeaderBytes
		trimmed, err := readChunkLine(source, &lineBudget)
		if err != nil {
			return err
		}
		sizePart, _, _ := strings.Cut(trimmed, ";")
		chunkSize, err := strconv.ParseInt(strings.TrimSpace(sizePart), 16, 64)
		if err != nil || chunkSize < 0 {
			return errMalformedChunked
		}
		if _, err := io.WriteString(destination, trimmed+"\r\n"); err != nil {
			return err
		}
		if chunkSize == 0 {
			trailerBudget := maxHeaderBytes
			for {
				trimmedTrailer, err := readChunkLine(source, &trailerBudget)
				if err != nil {
					return err
				}
				if _, err := io.WriteString(destination, trimmedTrailer+"\r\n"); err != nil {
					return err
				}
				if trimmedTrailer == "" {
					return nil
				}
			}
		}
		if _, err := io.CopyN(destination, source, chunkSize); err != nil {
			return err
		}
		crlfBudget := 2
		crlf, err := readChunkLine(source, &crlfBudget)
		if err != nil || crlf != "" {
			return errMalformedChunked
		}
		if _, err := io.WriteString(destination, "\r\n"); err != nil {
			return err
		}
	}
}

func writeErrorResponse(writer io.Writer, statusCode int, reasonPhrase, body string, extraHeaders []headerField) {
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	var buffer bytes.Buffer
	fmt.Fprintf(&buffer, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n", statusCode, reasonPhrase, len(body))
	for _, field := range extraHeaders {
		buffer.WriteString(field.name)
		buffer.WriteString(": ")
		buffer.WriteString(field.value)
		buffer.WriteString("\r\n")
	}
	buffer.WriteString("\r\n")
	buffer.WriteString(body)
	_, _ = writer.Write(buffer.Bytes())
}

// Pipe copies both directions until both end, half-closing each side when
// its source ends.
func Pipe(left, right net.Conn) {
	var group sync.WaitGroup
	group.Add(2)
	copyHalf := func(destination, source net.Conn) {
		defer group.Done()
		_, _ = io.Copy(destination, source)
		if closer, ok := destination.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		} else {
			_ = destination.Close()
		}
	}
	go copyHalf(left, right)
	go copyHalf(right, left)
	group.Wait()
	left.Close()
	right.Close()
}
