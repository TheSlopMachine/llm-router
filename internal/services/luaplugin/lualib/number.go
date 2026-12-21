package lualib

import (
	"math"
	"strconv"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// FormatNumber renders a number the way Lua 5.1 does with "%.14g".
func FormatNumber(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		if math.Signbit(value) {
			return "-nan"
		}
		return "nan"
	}
	return strconv.FormatFloat(value, 'g', 14, 64)
}

// ParseNumber converts text the way Lua 5.1 tonumber does in base 10:
// decimal numbers with exponents, hexadecimal integers, and surrounding
// whitespace. Infinity and NaN spellings are rejected.
func ParseNumber(text string) (float64, bool) {
	trimmed := strings.TrimFunc(text, func(r rune) bool { return r < 256 && isSpace(byte(r)) })
	if trimmed == "" {
		return 0, false
	}
	body := trimmed
	negative := false
	if body[0] == '-' || body[0] == '+' {
		negative = body[0] == '-'
		body = body[1:]
	}
	if len(body) > 2 && body[0] == '0' && (body[1] == 'x' || body[1] == 'X') {
		value, err := strconv.ParseUint(body[2:], 16, 64)
		if err != nil {
			return 0, false
		}
		result := float64(value)
		if negative {
			result = -result
		}
		return result, true
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !isDigit(c) && c != '.' && c != 'e' && c != 'E' && c != '+' && c != '-' {
			return 0, false
		}
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		var numberError *strconv.NumError
		if !asNumberError(err, &numberError) || numberError.Err != strconv.ErrRange {
			return 0, false
		}
	}
	return value, true
}

func asNumberError(err error, target **strconv.NumError) bool {
	numberError, ok := err.(*strconv.NumError)
	if ok {
		*target = numberError
	}
	return ok
}

// parseInteger converts text in a base from 2 to 36, like strtoul in
// Lua 5.1 tonumber(e, base).
func parseInteger(text string, base int) (float64, bool) {
	trimmed := strings.TrimFunc(text, func(r rune) bool { return r < 256 && isSpace(byte(r)) })
	if trimmed == "" {
		return 0, false
	}
	negative := false
	if trimmed[0] == '-' || trimmed[0] == '+' {
		negative = trimmed[0] == '-'
		trimmed = trimmed[1:]
	}
	if trimmed == "" {
		return 0, false
	}
	var result float64
	for i := 0; i < len(trimmed); i++ {
		c := toLower(trimmed[i])
		var digit int
		switch {
		case isDigit(c):
			digit = int(c - '0')
		case c >= 'a' && c <= 'z':
			digit = int(c-'a') + 10
		default:
			return 0, false
		}
		if digit >= base {
			return 0, false
		}
		result = result*float64(base) + float64(digit)
	}
	if negative {
		result = -result
	}
	return result, true
}

// ToString converts any value like Lua tostring, with Lua 5.1 number text.
func ToString(L *lua.LState, value lua.LValue) string {
	if number, ok := value.(lua.LNumber); ok {
		return FormatNumber(float64(number))
	}
	return L.ToStringMeta(value).String()
}

func baseToString(L *lua.LState) int {
	value := L.CheckAny(1)
	if number, ok := value.(lua.LNumber); ok {
		L.Push(lua.LString(FormatNumber(float64(number))))
		return 1
	}
	if field := L.GetMetaField(value, "__tostring"); field != lua.LNil {
		L.Push(field)
		L.Push(value)
		L.Call(1, 1)
		if _, ok := L.Get(-1).(lua.LString); !ok {
			L.RaiseError("'__tostring' must return a string")
		}
		return 1
	}
	L.Push(lua.LString(value.String()))
	return 1
}

func baseToNumber(L *lua.LState) int {
	value := L.CheckAny(1)
	base := L.OptInt(2, 10)
	if base == 10 {
		switch typed := value.(type) {
		case lua.LNumber:
			L.Push(typed)
		case lua.LString:
			if number, ok := ParseNumber(string(typed)); ok {
				L.Push(lua.LNumber(number))
			} else {
				L.Push(lua.LNil)
			}
		default:
			L.Push(lua.LNil)
		}
		return 1
	}
	if base < 2 || base > 36 {
		L.ArgError(2, "base out of range")
	}
	text := ""
	switch typed := value.(type) {
	case lua.LNumber:
		text = FormatNumber(float64(typed))
	case lua.LString:
		text = string(typed)
	default:
		L.ArgError(1, "string expected, got "+value.Type().String())
	}
	if number, ok := parseInteger(text, base); ok {
		L.Push(lua.LNumber(number))
	} else {
		L.Push(lua.LNil)
	}
	return 1
}
