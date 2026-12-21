package luaplugin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// WebSocket limits.
const (
	maxSocketsPerCall     = pluginspec.WebSocketsPerCall
	maxSocketMessage      = pluginspec.WebSocketMessageBytes
	defaultSocketTimeout  = 5 * time.Minute
	defaultReceiveTimeout = 60 * time.Second
)

// luaSocket is the Go side of one socket object.
type luaSocket struct {
	inv        *invocation
	connection *websocket.Conn
	ctx        context.Context
	cancel     context.CancelFunc
	closed     bool
}

func (client *httpClient) luaWebSocket(L *lua.LState) int {
	inv := client.inv
	rawURL := L.CheckString(2)
	options := luavalue.CheckOptions(L, L.Get(3), "client:websocket", "headers", "timeout", "bearer", "proxy", "cookies", "protocols")
	if inv.sockets >= maxSocketsPerCall {
		L.RaiseError("client:websocket: at most %d sockets per call", maxSocketsPerCall)
	}
	if client.container != nil {
		L.RaiseError("client:websocket: container clients do not open sockets")
	}
	checked := rawURL
	switch {
	case strings.HasPrefix(rawURL, "wss://"):
		checked = "https://" + strings.TrimPrefix(rawURL, "wss://")
	case strings.HasPrefix(rawURL, "ws://"):
		checked = "http://" + strings.TrimPrefix(rawURL, "ws://")
	default:
		L.RaiseError("client:websocket: the url must start with ws:// or wss://")
	}
	if _, err := client.guard.checkURL(checked); err != nil {
		L.RaiseError("client:websocket: request blocked: %s", err.Error())
	}
	requestOptions := client.defaults.clone()
	for name, value := range options.StringMap("headers") {
		requestOptions.headers[strings.ToLower(name)] = value
	}
	if options.Has("bearer") {
		requestOptions.bearer = options.String("bearer", "")
	}
	if options.Has("proxy") {
		requestOptions.proxy = inv.readProxyChoice(L, options.Get("proxy"), "client:websocket")
	}
	if options.Has("cookies") {
		jar, ok := cookieJarFrom(options.Get("cookies"))
		if !ok {
			options.Fail("cookies", "must be a cookie jar from http.cookie_jar")
		}
		requestOptions.cookies = jar
	}
	timeout := options.Duration("timeout", defaultSocketTimeout, time.Second, maxHTTPTimeout)
	header := http.Header{}
	for name, value := range requestOptions.headers {
		if name == "host" {
			L.RaiseError("client:websocket: a Host header is not allowed")
		}
		header.Set(name, value)
	}
	if requestOptions.bearer != "" {
		header.Set("Authorization", "Bearer "+requestOptions.bearer)
	}
	if requestOptions.cookies != nil {
		probe, err := http.NewRequest(http.MethodGet, checked, nil)
		if err == nil {
			requestOptions.cookies.apply(probe)
			if cookie := probe.Header.Get("Cookie"); cookie != "" {
				header.Set("Cookie", cookie)
			}
		}
	}
	roundTripper, exitURL, err := client.roundTripper(requestOptions)
	if err != nil {
		luaerror.Raise(L, client.transportError(err, exitURL == ""))
	}
	ctx, cancel := context.WithTimeout(inv.ctx, timeout)
	connection, response, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: roundTripper, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		HTTPHeader:   header,
		Subprotocols: options.StringList("protocols"),
	})
	if err != nil {
		cancel()
		if response != nil && response.StatusCode >= 400 {
			luaerror.Raise(L, luaerror.New(luaerror.ConstructorForStatus(response.StatusCode), "websocket handshake answers "+response.Status))
		}
		luaerror.Raise(L, client.transportError(err, exitURL == ""))
	}
	if requestOptions.cookies != nil && response != nil {
		requestOptions.cookies.store(response)
	}
	connection.SetReadLimit(maxSocketMessage)
	socket := &luaSocket{inv: inv, connection: connection, ctx: ctx, cancel: cancel}
	inv.sockets++
	inv.onClose(socket.shutdown)
	L.Push(socket.value(L))
	return 1
}

func (socket *luaSocket) shutdown() {
	if socket.closed {
		return
	}
	socket.closed = true
	socket.connection.Close(websocket.StatusNormalClosure, "")
	socket.cancel()
}

const socketMetatableKey = "luaplugin.socket"

func checkSocket(L *lua.LState) *luaSocket {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if socket, ok := userdata.Value.(*luaSocket); ok {
			return socket
		}
	}
	L.RaiseError("a socket method needs the socket: call it with ':'")
	return nil
}

func (socket *luaSocket) value(L *lua.LState) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = socket
	metatable, ok := L.G.Registry.RawGetString(socketMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := L.NewTable()
		methods.RawSetString("send", L.NewFunction(func(L *lua.LState) int {
			socket := checkSocket(L)
			data := L.CheckString(2)
			options := luavalue.CheckOptions(L, L.Get(3), "socket:send", "binary")
			if socket.closed {
				L.RaiseError("socket:send: the socket is closed")
			}
			kind := websocket.MessageText
			if options.Bool("binary", false) {
				kind = websocket.MessageBinary
			}
			if err := socket.connection.Write(socket.ctx, kind, []byte(data)); err != nil {
				socket.raise(L, err)
			}
			return 0
		}))
		methods.RawSetString("receive", L.NewFunction(func(L *lua.LState) int {
			socket := checkSocket(L)
			options := luavalue.CheckOptions(L, L.Get(2), "socket:receive", "timeout")
			L.Push(socket.receive(L, options.Duration("timeout", defaultReceiveTimeout, time.Millisecond, maxHTTPTimeout)))
			return 1
		}))
		methods.RawSetString("frames", L.NewFunction(func(L *lua.LState) int {
			socket := checkSocket(L)
			L.Push(L.NewFunction(func(L *lua.LState) int {
				L.Push(socket.receive(L, maxHTTPTimeout))
				return 1
			}))
			return 1
		}))
		methods.RawSetString("close", L.NewFunction(func(L *lua.LState) int {
			socket := checkSocket(L)
			if socket.closed {
				return 0
			}
			code := websocket.StatusCode(L.OptInt(2, int(websocket.StatusNormalClosure)))
			reason := L.OptString(3, "")
			socket.closed = true
			socket.connection.Close(code, reason)
			socket.cancel()
			return 0
		}))
		metatable.RawSetString("__index", methods)
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(socketMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

// receive reads one message, or returns nil once the socket closed.
func (socket *luaSocket) receive(L *lua.LState, timeout time.Duration) lua.LValue {
	if socket.closed {
		return lua.LNil
	}
	ctx, cancel := context.WithTimeout(socket.ctx, timeout)
	defer cancel()
	kind, data, err := socket.connection.Read(ctx)
	if err != nil {
		status := websocket.CloseStatus(err)
		if status != -1 || errors.Is(err, context.Canceled) && socket.inv.ctx.Err() == nil {
			socket.closed = true
			socket.cancel()
			return lua.LNil
		}
		if socket.inv.ctx.Err() != nil {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		if errors.Is(err, context.DeadlineExceeded) {
			luaerror.Raise(L, &luaerror.Error{Code: luaerror.CodeTimeout, Status: 504, Source: luaerror.SourceTransport, Reason: "timeout", Message: "no websocket message arrived in time", Retryable: true})
		}
		socket.raise(L, err)
	}
	L.CheckAllocation(int64(len(data)))
	frame := L.NewTable()
	if kind == websocket.MessageBinary {
		frame.RawSetString("type", lua.LString("binary"))
	} else {
		frame.RawSetString("type", lua.LString("text"))
	}
	frame.RawSetString("data", lua.LString(data))
	return frame
}

func (socket *luaSocket) raise(L *lua.LState, err error) {
	if socket.inv.ctx.Err() != nil {
		luaerror.Raise(L, luaerror.Cancelled())
	}
	reason := markDeadReason(err)
	if reason == "" {
		reason = "network"
	}
	luaerror.Raise(L, &luaerror.Error{Code: luaerror.CodeUpstream, Status: 502, Source: luaerror.SourceTransport, Reason: reason, Message: err.Error(), Retryable: !socket.inv.replyStarted()})
}
