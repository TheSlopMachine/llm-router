// Package luaerror is the typed error object of the plugin API and the
// errors module that builds, tests and catches it.
package luaerror

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// Codes of the error constructors.
const (
	CodeInvalidRequest = "invalid_request_error"
	CodeContextLength  = "context_length_exceeded"
	CodeAuthentication = "authentication_error"
	CodePayment        = "payment_required"
	CodePermission     = "permission_denied"
	CodeModelNotFound  = "model_not_found"
	CodeRateLimit      = "rate_limit"
	CodeQuota          = "insufficient_quota"
	CodeOverloaded     = "overloaded"
	CodeTimeout        = "timeout"
	CodeUnavailable    = "unavailable"
	CodeUpstream       = "upstream_error"
	CodeCancelled      = "cancelled"
)

// Sources of an error.
const (
	SourcePlugin    = "plugin"
	SourceTransport = "transport"
	SourceDocker    = "docker"
	SourceProxy     = "proxy"
)

// Constructor is one errors.<name> function.
type Constructor struct {
	Name   string
	Code   string
	Status int
}

// Constructors lists every errors.<name> constructor in contract order.
var Constructors = []Constructor{
	{"invalid_request", CodeInvalidRequest, 400},
	{"context_length", CodeContextLength, 400},
	{"authentication", CodeAuthentication, 401},
	{"payment", CodePayment, 402},
	{"permission", CodePermission, 403},
	{"model_not_found", CodeModelNotFound, 404},
	{"rate_limit", CodeRateLimit, 429},
	{"quota", CodeQuota, 429},
	{"overloaded", CodeOverloaded, 503},
	{"timeout", CodeTimeout, 504},
	{"unavailable", CodeUnavailable, 503},
	{"upstream", CodeUpstream, 502},
}

// DefaultStatus returns the status a code has without an override.
func DefaultStatus(code string) int {
	for _, constructor := range Constructors {
		if constructor.Code == code {
			return constructor.Status
		}
	}
	if code == CodeCancelled {
		return 499
	}
	return 502
}

// Error is the typed error a plugin raises or the router raises into it.
type Error struct {
	Code          string
	Message       string
	Status        int
	RetryAfter    time.Duration
	HasRetryAfter bool
	Param         string
	Detail        string
	Source        string
	Reason        string
	ProxyFault    bool
	Retryable     bool
}

func (e *Error) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Reason, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// New builds an error with the default status of code.
func New(code, message string) *Error {
	return &Error{Code: code, Message: message, Status: DefaultStatus(code), Source: SourcePlugin}
}

// WithRetryAfter sets the retry hint.
func (e *Error) WithRetryAfter(wait time.Duration) *Error {
	e.RetryAfter = wait
	e.HasRetryAfter = true
	return e
}

// Cancelled is the error raised when the caller went away.
func Cancelled() *Error {
	return &Error{Code: CodeCancelled, Message: "the caller went away", Status: 499, Source: SourcePlugin}
}

const metatableKey = "luaerror.metatable"

func metatable(L *lua.LState) *lua.LTable {
	if table, ok := L.G.Registry.RawGetString(metatableKey).(*lua.LTable); ok {
		return table
	}
	table := L.NewTable()
	table.RawSetString("__index", L.NewFunction(errorIndex))
	table.RawSetString("__tostring", L.NewFunction(func(L *lua.LState) int {
		e, _ := From(L.Get(1))
		L.Push(lua.LString(e.Error()))
		return 1
	}))
	table.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
		L.RaiseError("an error object is read-only")
		return 0
	}))
	table.RawSetString("__metatable", lua.LFalse)
	L.G.Registry.RawSetString(metatableKey, table)
	return table
}

func errorIndex(L *lua.LState) int {
	e, _ := From(L.Get(1))
	switch L.CheckString(2) {
	case "code":
		L.Push(lua.LString(e.Code))
	case "message":
		L.Push(lua.LString(e.Message))
	case "status":
		L.Push(lua.LNumber(e.Status))
	case "retry_after":
		if e.HasRetryAfter {
			L.Push(lua.LNumber(e.RetryAfter.Seconds()))
		} else {
			L.Push(lua.LNil)
		}
	case "param":
		pushOptional(L, e.Param)
	case "detail":
		pushOptional(L, e.Detail)
	case "source":
		L.Push(lua.LString(e.Source))
	case "reason":
		pushOptional(L, e.Reason)
	case "proxy_fault":
		L.Push(lua.LBool(e.ProxyFault))
	case "retryable":
		L.Push(lua.LBool(e.Retryable))
	default:
		L.Push(lua.LNil)
	}
	return 1
}

func pushOptional(L *lua.LState, value string) {
	if value == "" {
		L.Push(lua.LNil)
		return
	}
	L.Push(lua.LString(value))
}

// Value returns the Lua error object for e.
func Value(L *lua.LState, e *Error) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = e
	userdata.Metatable = metatable(L)
	return userdata
}

// Raise raises e as a Lua error.
func Raise(L *lua.LState, e *Error) {
	L.Error(Value(L, e), 0)
}

// From returns the error behind a Lua error object.
func From(value lua.LValue) (*Error, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	e, ok := userdata.Value.(*Error)
	return e, ok
}

// FromAPIError returns the typed error inside a failed protected call.
func FromAPIError(err error) (*Error, bool) {
	apiError, ok := err.(*lua.ApiError)
	if !ok {
		return nil, false
	}
	return From(apiError.Object)
}

// Response is what errors.from_response reads from an HTTP response.
type Response interface {
	StatusCode() int
	HeaderValue(name string) string
	BodyPrefix(limit int) []byte
}

// ParseRetryAfter reads a Retry-After value: seconds or an HTTP date.
func ParseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds >= 0 && !math.IsInf(seconds, 0) {
		return time.Duration(seconds * float64(time.Second)), true
	}
	if at, err := http.ParseTime(value); err == nil {
		wait := at.Sub(now)
		if wait < 0 {
			wait = 0
		}
		return wait, true
	}
	return 0, false
}

// MessageFromBody reads the error message from an OpenAI, Anthropic or
// Google error body, or returns the start of the body.
func MessageFromBody(body []byte) string {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err == nil {
		if message := findMessage(decoded, 0); message != "" {
			return message
		}
	}
	text := strings.TrimSpace(string(body))
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

func findMessage(value any, depth int) string {
	if depth > 4 {
		return ""
	}
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if message := findMessage(item, depth+1); message != "" {
				return message
			}
		}
	case map[string]any:
		if inner, ok := typed["error"]; ok {
			if text, ok := inner.(string); ok && text != "" {
				if description, ok := typed["error_description"].(string); ok && description != "" {
					return description
				}
				return text
			}
			if message := findMessage(inner, depth+1); message != "" {
				return message
			}
		}
		for _, field := range []string{"message", "detail", "error_description", "msg"} {
			if text, ok := typed[field].(string); ok && text != "" {
				return text
			}
		}
	}
	return ""
}

// ConstructorForStatus maps an upstream status to a constructor code.
func ConstructorForStatus(status int) string {
	switch {
	case status == 400 || status == 404 || status == 413 || status == 422:
		return CodeInvalidRequest
	case status == 401:
		return CodeAuthentication
	case status == 402:
		return CodePayment
	case status == 403:
		return CodePermission
	case status == 408 || status == 504:
		return CodeTimeout
	case status == 429:
		return CodeRateLimit
	case status == 503:
		return CodeOverloaded
	case status >= 500:
		return CodeUpstream
	default:
		return CodeUpstream
	}
}

// FromResponse builds the error errors.from_response returns.
func FromResponse(response Response, code string, now time.Time) *Error {
	status := response.StatusCode()
	if code == "" {
		code = ConstructorForStatus(status)
	}
	message := MessageFromBody(response.BodyPrefix(64 << 10))
	if message == "" {
		message = fmt.Sprintf("upstream answered %d %s", status, http.StatusText(status))
	}
	e := New(code, message)
	if wait, ok := ParseRetryAfter(response.HeaderValue("retry-after"), now); ok {
		e.WithRetryAfter(wait)
	}
	return e
}
