package luaerror

import (
	"fmt"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// sourceNames are the names errors.is accepts in place of a code.
var sourceNames = map[string]bool{
	SourcePlugin: true, SourceTransport: true, SourceDocker: true, SourceProxy: true,
}

// Options reads the trailing options of a constructor into e.
func applyOptions(L *lua.LState, e *Error, value lua.LValue, caller string) {
	options := luavalue.CheckOptions(L, value, caller, "status", "retry_after", "param", "detail")
	e.Status = options.Integer("status", e.Status, 400, 599)
	if options.Has("retry_after") {
		e.WithRetryAfter(options.Duration("retry_after", 0, 0, 90*24*time.Hour))
	}
	e.Param = options.String("param", "")
	e.Detail = options.String("detail", "")
}

// Open builds the errors module. now supplies the clock for Retry-After
// dates.
func Open(L *lua.LState, now func() time.Time) *lua.LTable {
	module := L.NewTable()
	for _, constructor := range Constructors {
		constructor := constructor
		caller := "errors." + constructor.Name
		module.RawSetString(constructor.Name, L.NewFunction(func(L *lua.LState) int {
			message := L.Get(1)
			text, ok := message.(lua.LString)
			if !ok || text == "" {
				L.RaiseError("%s: message must be a non-empty string", caller)
			}
			e := New(constructor.Code, string(text))
			applyOptions(L, e, L.Get(2), caller)
			L.Push(Value(L, e))
			return 1
		}))
	}
	module.RawSetString("from_response", L.NewFunction(func(L *lua.LState) int {
		userdata, ok := L.Get(1).(*lua.LUserData)
		var response Response
		if ok {
			response, ok = userdata.Value.(Response)
		}
		if !ok {
			L.RaiseError("errors.from_response: expected a response")
		}
		options := luavalue.CheckOptions(L, L.Get(2), "errors.from_response", "constructor", "status", "retry_after", "param", "detail")
		code := ""
		if name := options.String("constructor", ""); name != "" {
			for _, constructor := range Constructors {
				if constructor.Name == name {
					code = constructor.Code
				}
			}
			if code == "" {
				options.Fail("constructor", "is not an errors constructor: %q", name)
			}
		}
		e := FromResponse(response, code, now())
		if options.Has("status") {
			e.Status = options.Integer("status", e.Status, 400, 599)
		}
		if options.Has("retry_after") {
			e.WithRetryAfter(options.Duration("retry_after", 0, 0, 90*24*time.Hour))
		}
		e.Param = options.String("param", "")
		e.Detail = options.String("detail", "")
		L.Push(Value(L, e))
		return 1
	}))
	module.RawSetString("is", L.NewFunction(func(L *lua.LState) int {
		e, ok := From(L.Get(1))
		code := L.CheckString(2)
		if !ok {
			L.Push(lua.LFalse)
			return 1
		}
		if sourceNames[code] {
			L.Push(lua.LBool(e.Source == code))
			return 1
		}
		L.Push(lua.LBool(e.Code == code))
		return 1
	}))
	module.RawSetString("try", L.NewFunction(errorsTry))
	module.RawSetString("cancelled", Value(L, Cancelled()))
	module.RawSetString("traceback", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LString(Traceback(L, 1)))
		return 1
	}))
	return module
}

// errorsTry calls the body and turns a raised typed error into nil plus
// the error. Cancellation and crashes keep propagating.
func errorsTry(L *lua.LState) int {
	L.CheckFunction(1)
	if err := L.PCall(L.GetTop()-1, lua.MultRet, nil); err != nil {
		if e, ok := FromAPIError(err); ok && e.Code != CodeCancelled {
			L.SetTop(0)
			L.Push(lua.LNil)
			L.Push(err.(*lua.ApiError).Object)
			return 2
		}
		panic(err)
	}
	return L.GetTop()
}

// Traceback renders the Lua call stack from level, with file lines.
func Traceback(L *lua.LState, level int) string {
	var builder strings.Builder
	builder.WriteString("stack traceback:")
	for ; ; level++ {
		debug, ok := L.GetStack(level)
		if !ok {
			break
		}
		if _, err := L.GetInfo("Sln", debug, lua.LNil); err != nil {
			break
		}
		builder.WriteString("\n\t")
		if debug.CurrentLine > 0 {
			fmt.Fprintf(&builder, "%s:%d:", debug.Source, debug.CurrentLine)
		} else {
			fmt.Fprintf(&builder, "%s:", debug.Source)
		}
		if debug.Name != "" {
			fmt.Fprintf(&builder, " in function '%s'", debug.Name)
		} else if debug.What == "main" {
			builder.WriteString(" in main chunk")
		} else {
			builder.WriteString(" in function")
		}
	}
	return builder.String()
}
