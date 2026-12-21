package plugintest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/gopher-lua/pm"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// mockReply is one queued answer of a mock.
type mockReply struct {
	status  int
	headers http.Header
	body    []byte
	// fault, when set, fails the request at the transport instead.
	fault string
}

// mock answers the requests that match its method and target, one
// queued reply per request.
type mock struct {
	method  string
	target  string
	replies []mockReply
	used    int
}

// matches reports whether a request is for this mock. A target that
// starts with "^" is a Lua pattern over the full URL. Any other target is
// the full URL, or the URL without its query when the target has none.
func (item *mock) matches(method, address string) bool {
	if item.method != "*" && !strings.EqualFold(item.method, method) {
		return false
	}
	if strings.HasPrefix(item.target, "^") {
		found, err := pm.Find(item.target, []byte(address), 0, 1)
		return err == nil && len(found) > 0
	}
	if item.target == address {
		return true
	}
	if !strings.Contains(item.target, "?") {
		if index := strings.IndexByte(address, '?'); index >= 0 {
			return item.target == address[:index]
		}
	}
	return false
}

// recordedCall is one request a plugin sent.
type recordedCall struct {
	method  string
	url     string
	headers http.Header
	body    []byte
}

// mockHTTP is the transport of every plugin request in a case.
type mockHTTP struct {
	mutex      sync.Mutex
	mocks      []*mock
	calls      []recordedCall
	unexpected []string
}

func (transport *mockHTTP) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		_ = request.Body.Close()
		body = read
	}
	address := request.URL.String()
	transport.mutex.Lock()
	transport.calls = append(transport.calls, recordedCall{method: request.Method, url: address, headers: request.Header.Clone(), body: body})
	var reply *mockReply
	for _, item := range transport.mocks {
		if item.used < len(item.replies) && item.matches(request.Method, address) {
			reply = &item.replies[item.used]
			item.used++
			break
		}
	}
	if reply == nil {
		transport.unexpected = append(transport.unexpected, request.Method+" "+address)
	}
	transport.mutex.Unlock()
	if reply == nil {
		return nil, fmt.Errorf("no mock answers %s %s", request.Method, address)
	}
	if reply.fault != "" {
		return nil, transportFault(reply.fault)
	}
	return &http.Response{
		Status:        strconv.Itoa(reply.status) + " " + http.StatusText(reply.status),
		StatusCode:    reply.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        reply.headers.Clone(),
		Body:          io.NopCloser(bytes.NewReader(reply.body)),
		ContentLength: int64(len(reply.body)),
		Request:       request,
	}, nil
}

// faultReasons are the transport faults :fail accepts, named as the
// runtime reports them.
var faultReasons = []string{"timeout", "connection_refused", "connection_reset", "dns_resolution", "early_eof", "network"}

func transportFault(reason string) error {
	switch reason {
	case "timeout":
		return fmt.Errorf("mock timeout: %w", context.DeadlineExceeded)
	case "connection_refused":
		return &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	case "connection_reset":
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	case "dns_resolution":
		return &net.DNSError{Err: "no such host", Name: "mock", IsNotFound: true}
	case "early_eof":
		return io.EOF
	}
	return errors.New("mock network fault")
}

// leftover lists the mocks with replies nobody asked for.
func (transport *mockHTTP) leftover() []string {
	transport.mutex.Lock()
	defer transport.mutex.Unlock()
	var result []string
	for _, item := range transport.mocks {
		if left := len(item.replies) - item.used; left > 0 {
			result = append(result, fmt.Sprintf("%s %s (%d unused)", item.method, item.target, left))
		}
	}
	return result
}

func (transport *mockHTTP) unexpectedCalls() []string {
	transport.mutex.Lock()
	defer transport.mutex.Unlock()
	return append([]string{}, transport.unexpected...)
}

// value builds t.http.
func (transport *mockHTTP) value(L *lua.LState) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("on", L.NewFunction(func(L *lua.LState) int {
		method := strings.ToUpper(L.CheckString(2))
		target := L.CheckString(3)
		item := &mock{method: method, target: target}
		transport.mutex.Lock()
		transport.mocks = append(transport.mocks, item)
		transport.mutex.Unlock()
		L.Push(transport.mockValue(L, item))
		return 1
	}))
	table.RawSetString("expect_done", L.NewFunction(func(L *lua.LState) int {
		if left := transport.leftover(); len(left) > 0 {
			L.RaiseError("mocks never used: %s", strings.Join(left, ", "))
		}
		return 0
	}))
	metatable := L.NewTable()
	metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
		if L.CheckString(2) != "calls" {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(transport.callsValue(L))
		return 1
	}))
	L.SetMetatable(table, metatable)
	return table
}

func (transport *mockHTTP) mockValue(L *lua.LState, item *mock) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("reply", L.NewFunction(func(L *lua.LState) int {
		self := L.CheckTable(1)
		status := L.CheckInt(2)
		reply, err := readReply(L.OptTable(3, L.NewTable()))
		if err != nil {
			L.RaiseError("reply: %s", err.Error())
		}
		reply.status = status
		transport.mutex.Lock()
		item.replies = append(item.replies, reply)
		transport.mutex.Unlock()
		L.Push(self)
		return 1
	}))
	table.RawSetString("fail", L.NewFunction(func(L *lua.LState) int {
		self := L.CheckTable(1)
		reason := L.CheckString(2)
		known := false
		for _, candidate := range faultReasons {
			known = known || candidate == reason
		}
		if !known {
			L.RaiseError("fail: unknown reason %q, use one of %s", reason, strings.Join(faultReasons, ", "))
		}
		transport.mutex.Lock()
		item.replies = append(item.replies, mockReply{fault: reason})
		transport.mutex.Unlock()
		L.Push(self)
		return 1
	}))
	return table
}

// readReply reads the options of :reply: json, body, headers and events.
func readReply(options *lua.LTable) (mockReply, error) {
	reply := mockReply{headers: http.Header{}}
	if headers, ok := options.RawGetString("headers").(*lua.LTable); ok {
		var failure error
		headers.ForEach(func(key, value lua.LValue) {
			name, ok := key.(lua.LString)
			if !ok {
				failure = errors.New("header names must be strings")
				return
			}
			reply.headers.Set(string(name), lua.LVAsString(value))
		})
		if failure != nil {
			return reply, failure
		}
	}
	setType := func(kind string) {
		if reply.headers.Get("Content-Type") == "" {
			reply.headers.Set("Content-Type", kind)
		}
	}
	sources := 0
	if value := options.RawGetString("json"); value != lua.LNil {
		sources++
		encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
		if err != nil {
			return reply, fmt.Errorf("json: %w", err)
		}
		reply.body = encoded
		setType("application/json")
	}
	if value, ok := options.RawGetString("body").(lua.LString); ok {
		sources++
		reply.body = []byte(value)
	}
	if events, ok := options.RawGetString("events").(*lua.LTable); ok {
		sources++
		body, err := eventStream(events)
		if err != nil {
			return reply, err
		}
		reply.body = body
		setType("text/event-stream")
	}
	if sources > 1 {
		return reply, errors.New("give one of json, body and events")
	}
	return reply, nil
}

// eventStream encodes { { event, data, id }, ... } as server-sent events.
// A table data is JSON.
func eventStream(events *lua.LTable) ([]byte, error) {
	var buffer bytes.Buffer
	for i := 1; i <= events.Len(); i++ {
		event, ok := events.RawGetInt(i).(*lua.LTable)
		if !ok {
			return nil, fmt.Errorf("events[%d] must be a table", i)
		}
		if name, ok := event.RawGetString("event").(lua.LString); ok {
			buffer.WriteString("event: " + string(name) + "\n")
		}
		if id, ok := event.RawGetString("id").(lua.LString); ok {
			buffer.WriteString("id: " + string(id) + "\n")
		}
		data := event.RawGetString("data")
		text := ""
		switch typed := data.(type) {
		case lua.LString:
			text = string(typed)
		case *lua.LTable:
			encoded, err := luavalue.Encode(typed, luavalue.EncodeOptions{})
			if err != nil {
				return nil, fmt.Errorf("events[%d].data: %w", i, err)
			}
			text = string(encoded)
		default:
			return nil, fmt.Errorf("events[%d].data must be a string or a table", i)
		}
		for _, line := range strings.Split(text, "\n") {
			buffer.WriteString("data: " + line + "\n")
		}
		buffer.WriteString("\n")
	}
	return buffer.Bytes(), nil
}

// callsValue lists the requests so far: method, url, headers with
// lowercase names, body, and json when the body parses.
func (transport *mockHTTP) callsValue(L *lua.LState) *lua.LTable {
	transport.mutex.Lock()
	calls := append([]recordedCall{}, transport.calls...)
	transport.mutex.Unlock()
	list := L.NewTable()
	for _, call := range calls {
		entry := L.NewTable()
		entry.RawSetString("method", lua.LString(call.method))
		entry.RawSetString("url", lua.LString(call.url))
		headers := L.NewTable()
		names := make([]string, 0, len(call.headers))
		for name := range call.headers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			headers.RawSetString(strings.ToLower(name), lua.LString(strings.Join(call.headers.Values(name), ", ")))
		}
		entry.RawSetString("headers", headers)
		entry.RawSetString("body", lua.LString(call.body))
		if len(call.body) > 0 && json.Valid(call.body) {
			decoded, err := luavalue.Decode(L, call.body)
			if err != nil {
				L.RaiseError("decode the body of %s %s: %s", call.method, call.url, err.Error())
			}
			entry.RawSetString("json", decoded)
		}
		list.Append(entry)
	}
	return list
}
