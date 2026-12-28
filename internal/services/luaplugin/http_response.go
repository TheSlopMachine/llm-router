package luaplugin

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
)

var errBodyTooLarge = errors.New("response body is larger than max_body")

// httpResponse is the Go side of a response object.
type httpResponse struct {
	inv      *invocation
	response *http.Response
	reader   io.Reader
	options  requestOptions
	exitURL  string
	elapsed  time.Duration
	body     []byte
	buffered bool
	consumed bool
	charged  bool
	closed   bool
	// passThrough marks a response handed to the router to copy.
	passThrough bool
}

// LuaSize reports the buffered body to the memory walk.
func (r *httpResponse) LuaSize() int64 { return int64(len(r.body)) }

func (r *httpResponse) StatusCode() int { return r.response.StatusCode }

func (r *httpResponse) HeaderValue(name string) string { return r.response.Header.Get(name) }

// BodyPrefix returns up to limit bytes of the body, buffering it.
func (r *httpResponse) BodyPrefix(limit int) []byte {
	if !r.buffered && !r.consumed {
		_ = r.readAll()
	}
	if len(r.body) > limit {
		return r.body[:limit]
	}
	return r.body
}

func decodedReader(response *http.Response, decompress bool) (io.Reader, error) {
	if !decompress {
		return response.Body, nil
	}
	encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding")))
	switch encoding {
	case "", "identity":
		return response.Body, nil
	case "gzip", "x-gzip":
		return gzip.NewReader(response.Body)
	case "deflate":
		return flate.NewReader(response.Body), nil
	case "br":
		return brotli.NewReader(response.Body), nil
	case "zstd":
		decoder, err := zstd.NewReader(response.Body)
		if err != nil {
			return nil, err
		}
		return decoder.IOReadCloser(), nil
	}
	return response.Body, nil
}

func (inv *invocation) newResponse(response *http.Response, options requestOptions, exitURL string, elapsed time.Duration) (*httpResponse, error) {
	reader, err := decodedReader(response, options.decompress)
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	result := &httpResponse{inv: inv, response: response, reader: reader, options: options, exitURL: exitURL, elapsed: elapsed}
	return result, nil
}

// hold registers the closer of a response. client:all builds responses on
// worker goroutines, so the Lua goroutine calls this after Wait.
func (r *httpResponse) hold() {
	r.inv.onClose(func() {
		if !r.passThrough {
			r.close()
		}
	})
}

func (r *httpResponse) close() {
	if !r.closed {
		r.closed = true
		r.response.Body.Close()
	}
}

// readAll buffers the whole body up to max_body. It does not touch Lua.
func (r *httpResponse) readAll() error {
	if r.buffered {
		return nil
	}
	if r.consumed {
		return errors.New("the body was already read by an iterator")
	}
	data, err := io.ReadAll(io.LimitReader(r.reader, r.options.maxBody+1))
	r.close()
	if err != nil {
		return err
	}
	if int64(len(data)) > r.options.maxBody {
		return errBodyTooLarge
	}
	r.body = data
	r.buffered = true
	return nil
}

// charge counts a buffered body against the state's memory.
func (r *httpResponse) charge(L *lua.LState) error {
	if r.charged {
		return nil
	}
	L.CheckAllocation(int64(len(r.body)))
	L.AccountBytes(int64(len(r.body)))
	r.charged = true
	return nil
}

func (r *httpResponse) buffer(L *lua.LState) error {
	if r.buffered && r.charged {
		return nil
	}
	if !r.buffered {
		if free := L.MemoryLimit() - L.MemoryEstimate(); L.MemoryLimit() > 0 && free < r.options.maxBody {
			if declared := r.response.ContentLength; declared > 0 && declared > free {
				L.CheckAllocation(declared)
			}
		}
		if err := r.readAll(); err != nil {
			return err
		}
	}
	return r.charge(L)
}

const responseMetatableKey = "luaplugin.response"

func (r *httpResponse) value(L *lua.LState) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = r
	metatable, ok := L.G.Registry.RawGetString(responseMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__index", L.NewFunction(responseIndex))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(responseMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func checkResponse(L *lua.LState) *httpResponse {
	userdata, ok := L.Get(1).(*lua.LUserData)
	if ok {
		if response, ok := userdata.Value.(*httpResponse); ok {
			return response
		}
	}
	L.RaiseError("a response method needs the response: call it with ':'")
	return nil
}

func (r *httpResponse) raise(L *lua.LState, err error) {
	direct := r.exitURL == ""
	client := &httpClient{inv: r.inv}
	if !direct {
		if reason := bodyReadReason(err); reason != "" {
			r.inv.reportProxyFault(r.exitURL, reason)
		}
	}
	luaerror.Raise(L, client.transportError(err, direct))
}

func responseIndex(L *lua.LState) int {
	r := checkResponse(L)
	switch name := L.CheckString(2); name {
	case "status":
		L.Push(lua.LNumber(r.response.StatusCode))
	case "ok":
		L.Push(lua.LBool(r.response.StatusCode >= 200 && r.response.StatusCode < 300))
	case "headers":
		headers := L.NewTable()
		for key, values := range r.response.Header {
			if len(values) > 0 {
				headers.RawSetString(strings.ToLower(key), lua.LString(values[0]))
			}
		}
		L.Push(headers)
	case "body":
		if err := r.buffer(L); err != nil {
			r.raise(L, err)
		}
		L.Push(lua.LString(r.body))
	case "url":
		L.Push(lua.LString(r.response.Request.URL.String()))
	case "elapsed":
		L.Push(lua.LNumber(r.elapsed.Seconds()))
	case "exit":
		if r.exitURL == "" {
			L.Push(lua.LNil)
		} else {
			L.Push(r.inv.exitValue(&proxyExit{url: r.exitURL}))
		}
	case "header":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			r := checkResponse(L)
			value := r.response.Header.Get(L.CheckString(2))
			if value == "" {
				L.Push(lua.LNil)
			} else {
				L.Push(lua.LString(value))
			}
			return 1
		}))
	case "header_values":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			r := checkResponse(L)
			values := r.response.Header.Values(L.CheckString(2))
			table := L.CreateTable(len(values), 0)
			for i, value := range values {
				table.RawSetInt(i+1, lua.LString(value))
			}
			luavalue.SetShape(L, table, luavalue.ShapeArray)
			L.Push(table)
			return 1
		}))
	case "json":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			r := checkResponse(L)
			if err := r.buffer(L); err != nil {
				r.raise(L, err)
			}
			value, err := luavalue.Decode(L, r.body)
			if err != nil {
				luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "invalid JSON from upstream"))
			}
			L.Push(value)
			return 1
		}))
	case "lines":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			L.Push(checkResponse(L).iterator(L, "lines"))
			return 1
		}))
	case "chunks":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			L.Push(checkResponse(L).iterator(L, "chunks"))
			return 1
		}))
	case "events":
		L.Push(L.NewFunction(func(L *lua.LState) int {
			r := checkResponse(L)
			format := L.CheckString(2)
			switch format {
			case "sse", "ndjson", "json-seq", "aws-eventstream":
			default:
				L.ArgError(2, "format must be sse, ndjson, json-seq or aws-eventstream")
			}
			L.Push(r.iterator(L, format))
			return 1
		}))
	default:
		L.Push(lua.LNil)
	}
	return 1
}

// source returns the reader an iterator consumes.
func (r *httpResponse) source(L *lua.LState) io.Reader {
	if r.buffered {
		return bytes.NewReader(r.body)
	}
	if r.consumed {
		L.RaiseError("response: the body was already read")
	}
	r.consumed = true
	return r.reader
}

func (r *httpResponse) iterator(L *lua.LState, format string) lua.LValue {
	reader := bufio.NewReaderSize(r.source(L), 64<<10)
	done := false
	finish := func() {
		done = true
		if !r.buffered {
			r.close()
		}
	}
	readLine := func() (string, bool) {
		var line []byte
		for {
			chunk, prefix, err := reader.ReadLine()
			line = append(line, chunk...)
			if len(line) > maxLineBytes {
				finish()
				r.raise(L, errBodyTooLarge)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if len(line) > 0 {
						return string(line), true
					}
					finish()
					return "", false
				}
				finish()
				r.raise(L, err)
			}
			if !prefix {
				return string(line), true
			}
		}
	}
	switch format {
	case "lines":
		return L.NewFunction(func(L *lua.LState) int {
			if done {
				return 0
			}
			line, ok := readLine()
			if !ok {
				return 0
			}
			L.AccountBytes(int64(len(line)) + 16)
			L.Push(lua.LString(line))
			return 1
		})
	case "chunks":
		buffer := make([]byte, 32<<10)
		return L.NewFunction(func(L *lua.LState) int {
			if done {
				return 0
			}
			n, err := reader.Read(buffer)
			if n > 0 {
				L.AccountBytes(int64(n) + 16)
				L.Push(lua.LString(buffer[:n]))
				return 1
			}
			if errors.Is(err, io.EOF) || err == nil {
				finish()
				return 0
			}
			finish()
			r.raise(L, err)
			return 0
		})
	case "ndjson":
		return L.NewFunction(func(L *lua.LState) int {
			for !done {
				line, ok := readLine()
				if !ok {
					return 0
				}
				if strings.TrimSpace(line) == "" {
					continue
				}
				value, err := luavalue.Decode(L, []byte(line))
				if err != nil {
					finish()
					luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "invalid JSON line from upstream"))
				}
				L.Push(value)
				return 1
			}
			return 0
		})
	case "json-seq":
		return L.NewFunction(func(L *lua.LState) int {
			for !done {
				record, err := reader.ReadBytes(0x1e)
				text := strings.TrimSpace(strings.TrimRight(string(record), "\x1e"))
				if text != "" {
					value, decodeError := luavalue.Decode(L, []byte(text))
					if decodeError != nil {
						finish()
						luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "invalid JSON record from upstream"))
					}
					if err != nil {
						finish()
					}
					L.Push(value)
					return 1
				}
				if err != nil {
					if !errors.Is(err, io.EOF) {
						finish()
						r.raise(L, err)
					}
					finish()
				}
			}
			return 0
		})
	case "aws-eventstream":
		return L.NewFunction(func(L *lua.LState) int {
			if done {
				return 0
			}
			frame, err := stdlib.ReadEventFrame(reader)
			if errors.Is(err, io.EOF) {
				finish()
				return 0
			}
			if errors.Is(err, stdlib.ErrEventStreamChecksum) {
				finish()
				luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "event stream checksum mismatch"))
			}
			if err != nil {
				finish()
				r.raise(L, err)
			}
			L.AccountBytes(int64(len(frame.Payload)) + 64)
			L.Push(stdlib.EventFrameValue(L, frame))
			return 1
		})
	}
	return L.NewFunction(func(L *lua.LState) int {
		for !done {
			var event, id, retry string
			var data []string
			hasData := false
			for {
				line, ok := readLine()
				if !ok {
					if hasData {
						break
					}
					return 0
				}
				if line == "" {
					if hasData || event != "" {
						break
					}
					continue
				}
				if strings.HasPrefix(line, ":") {
					continue
				}
				field, value, _ := strings.Cut(line, ":")
				value = strings.TrimPrefix(value, " ")
				switch field {
				case "event":
					event = value
				case "data":
					data = append(data, value)
					hasData = true
				case "id":
					id = value
				case "retry":
					retry = value
				}
			}
			L.Push(sseEventValue(L, event, strings.Join(data, "\n"), id, retry))
			return 1
		}
		return 0
	})
}

func sseEventValue(L *lua.LState, event, data, id, retry string) lua.LValue {
	table := L.NewTable()
	if event != "" {
		table.RawSetString("event", lua.LString(event))
	}
	table.RawSetString("data", lua.LString(data))
	if id != "" {
		table.RawSetString("id", lua.LString(id))
	}
	if retry != "" {
		table.RawSetString("retry", lua.LString(retry))
	}
	L.AccountBytes(int64(len(data)) + 64)
	payload := data
	table.RawSetString("json", L.NewFunction(func(L *lua.LState) int {
		value, err := luavalue.Decode(L, []byte(payload))
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "invalid JSON in an upstream event"))
		}
		L.Push(value)
		return 1
	}))
	return table
}

// markDeadReason names a proxy fault before the first byte, or "".
func markDeadReason(err error) string {
	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		return "dns_resolution"
	}
	var certificateError *tls.CertificateVerificationError
	if errors.As(err, &certificateError) {
		return "tls_certificate_verification"
	}
	var headerError tls.RecordHeaderError
	if errors.As(err, &headerError) {
		return "tls_handshake"
	}
	switch {
	case isConnRefused(err):
		return "connection_refused"
	case isConnReset(err):
		return "connection_reset"
	case isBrokenPipe(err):
		return "broken_pipe"
	case errors.Is(err, io.EOF):
		return "early_eof"
	}
	return ""
}

// bodyReadReason names a fault while reading a body, or "".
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
