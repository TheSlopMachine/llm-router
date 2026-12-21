// Package stdlib holds the pure Go modules of the plugin standard library:
// json, text, bit, regex, time, encoding, crypto, jwt and aws.
package stdlib

import (
	"context"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
)

// Clock is the time source of a state. Tests freeze it.
type Clock interface {
	Now() time.Time
	Monotonic() time.Duration
	// Sleep blocks for duration or until ctx ends.
	Sleep(ctx context.Context, duration time.Duration) error
}

type systemClock struct{ start time.Time }

func (c systemClock) Now() time.Time { return time.Now() }

func (c systemClock) Monotonic() time.Duration { return time.Since(c.start) }

func (c systemClock) Sleep(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SystemClock is the real clock.
func SystemClock() Clock { return systemClock{start: time.Now()} }

// Environment is what the modules need from the state that loads them.
type Environment struct {
	Clock Clock
	// SleepAllowed reports whether time.sleep may block in the current
	// call. Views may not sleep.
	SleepAllowed func(L *lua.LState) bool
}

// Opener builds one module table in a state.
type Opener func(L *lua.LState) lua.LValue

// Modules returns the openers of every module in this package.
func Modules(environment Environment) map[string]Opener {
	return map[string]Opener{
		"json":     func(L *lua.LState) lua.LValue { return OpenJSON(L) },
		"text":     func(L *lua.LState) lua.LValue { return OpenText(L) },
		"bit":      func(L *lua.LState) lua.LValue { return OpenBit(L) },
		"regex":    func(L *lua.LState) lua.LValue { return OpenRegex(L) },
		"time":     func(L *lua.LState) lua.LValue { return OpenTime(L, environment) },
		"encoding": func(L *lua.LState) lua.LValue { return OpenEncoding(L) },
		"crypto":   func(L *lua.LState) lua.LValue { return OpenCrypto(L) },
		"jwt":      func(L *lua.LState) lua.LValue { return OpenJWT(L, environment.Clock) },
		"aws":      func(L *lua.LState) lua.LValue { return OpenAWS(L, environment.Clock) },
	}
}

// raiseCancelled raises errors.cancelled when ctx ended.
func raiseCancelled(L *lua.LState) {
	if ctx := L.Context(); ctx != nil && ctx.Err() != nil {
		luaerror.Raise(L, luaerror.Cancelled())
	}
}

func function(L *lua.LState, table *lua.LTable, name string, body lua.LGFunction) {
	table.RawSetString(name, L.NewFunction(body))
}

// pushString pushes a string and charges it to the state's memory.
func pushString(L *lua.LState, text string) {
	L.AccountBytes(int64(len(text)) + 16)
	L.Push(lua.LString(text))
}
