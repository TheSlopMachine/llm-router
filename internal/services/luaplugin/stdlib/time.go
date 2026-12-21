package stdlib

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

func unixSeconds(at time.Time) float64 {
	return math.Round(float64(at.UnixMilli())) / 1000
}

func fromUnix(seconds float64) time.Time {
	whole, fraction := math.Modf(seconds)
	return time.Unix(int64(whole), int64(fraction*1e9)).UTC()
}

// ParseTime reads text in one of the time module formats.
func ParseTime(text, format string) (time.Time, error) {
	switch format {
	case "", "iso8601":
		return time.Parse(time.RFC3339Nano, text)
	case "http":
		return http.ParseTime(text)
	case "unix":
		seconds, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return time.Time{}, err
		}
		return fromUnix(seconds), nil
	case "unix_ms":
		milliseconds, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return time.Time{}, err
		}
		return fromUnix(milliseconds / 1000), nil
	default:
		return time.Parse(format, text)
	}
}

// FormatTime renders at in one of the time module formats.
func FormatTime(at time.Time, format string) string {
	switch format {
	case "", "iso8601":
		if at.Nanosecond() == 0 {
			return at.Format(time.RFC3339)
		}
		return at.Format("2006-01-02T15:04:05.000Z07:00")
	case "http":
		return at.UTC().Format(http.TimeFormat)
	case "unix":
		return strconv.FormatInt(at.Unix(), 10)
	case "unix_ms":
		return strconv.FormatInt(at.UnixMilli(), 10)
	default:
		return at.Format(format)
	}
}

// OpenTime builds the time module.
func OpenTime(L *lua.LState, environment Environment) *lua.LTable {
	clock := environment.Clock
	module := L.NewTable()
	function(L, module, "now", func(L *lua.LState) int {
		L.Push(lua.LNumber(unixSeconds(clock.Now())))
		return 1
	})
	function(L, module, "monotonic", func(L *lua.LState) int {
		L.Push(lua.LNumber(clock.Monotonic().Seconds()))
		return 1
	})
	function(L, module, "parse", func(L *lua.LState) int {
		text := L.CheckString(1)
		format := L.OptString(2, "iso8601")
		at, err := ParseTime(text, format)
		if err != nil {
			L.RaiseError("time.parse: %s", err.Error())
		}
		L.Push(lua.LNumber(float64(at.UnixNano()) / 1e9))
		return 1
	})
	function(L, module, "format", func(L *lua.LState) int {
		seconds := float64(L.CheckNumber(1))
		format := L.OptString(2, "iso8601")
		options := luavalue.CheckOptions(L, L.Get(3), "time.format", "zone")
		at := fromUnix(seconds)
		if zone := options.String("zone", "UTC"); zone != "UTC" {
			location, err := time.LoadLocation(zone)
			if err != nil {
				options.Fail("zone", "is unknown: %q", zone)
			}
			at = at.In(location)
		}
		L.Push(lua.LString(FormatTime(at, format)))
		return 1
	})
	function(L, module, "duration", func(L *lua.LState) int {
		duration, err := luavalue.DurationValue(L.Get(1))
		if err != nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(duration.Seconds()))
		return 1
	})
	function(L, module, "format_duration", func(L *lua.LState) int {
		seconds := float64(L.CheckNumber(1))
		if seconds < 0 {
			seconds = 0
		}
		L.Push(lua.LString(luavalue.FormatDuration(time.Duration(seconds * float64(time.Second)))))
		return 1
	})
	function(L, module, "sleep", func(L *lua.LState) int {
		if environment.SleepAllowed != nil && !environment.SleepAllowed(L) {
			L.RaiseError("time.sleep is not allowed here")
		}
		duration, err := luavalue.DurationValue(L.Get(1))
		if err != nil {
			L.ArgError(1, err.Error())
		}
		ctx := L.Context()
		if ctx == nil {
			L.RaiseError("time.sleep needs a call context")
		}
		if deadline, ok := ctx.Deadline(); ok {
			if left := time.Until(deadline); left < duration {
				duration = left
			}
		}
		if err := clock.Sleep(ctx, duration); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				luaerror.Raise(L, luaerror.New(luaerror.CodeTimeout, "the call ran out of time"))
			}
			luaerror.Raise(L, luaerror.Cancelled())
		}
		return 0
	})
	return module
}
