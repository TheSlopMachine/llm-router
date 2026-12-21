package plugintest

import (
	"fmt"
	"sort"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
)

// equalValues compares two values; tables compare by content.
func equalValues(left, right lua.LValue, depth int) bool {
	if depth > 64 {
		return false
	}
	leftTable, leftIsTable := left.(*lua.LTable)
	rightTable, rightIsTable := right.(*lua.LTable)
	if !leftIsTable || !rightIsTable {
		if leftError, ok := luaerror.From(left); ok {
			rightError, ok := luaerror.From(right)
			return ok && leftError.Code == rightError.Code && leftError.Message == rightError.Message
		}
		return left == right || (left.Type() == lua.LTNumber && right.Type() == lua.LTNumber && lua.LVAsNumber(left) == lua.LVAsNumber(right))
	}
	if leftTable == rightTable {
		return true
	}
	equal := true
	count := 0
	leftTable.ForEach(func(key, value lua.LValue) {
		count++
		if equal && !equalValues(value, rightTable.RawGet(key), depth+1) {
			equal = false
		}
	})
	if !equal {
		return false
	}
	rightCount := 0
	rightTable.ForEach(func(lua.LValue, lua.LValue) { rightCount++ })
	return count == rightCount
}

// describe renders a value for a failure message.
func describe(L *lua.LState, value lua.LValue, depth int) string {
	switch typed := value.(type) {
	case lua.LString:
		return fmt.Sprintf("%q", string(typed))
	case *lua.LTable:
		if depth > 4 {
			return "{...}"
		}
		var parts []string
		length := typed.Len()
		for i := 1; i <= length; i++ {
			parts = append(parts, describe(L, typed.RawGetInt(i), depth+1))
		}
		var named []string
		typed.ForEach(func(key, item lua.LValue) {
			if number, ok := key.(lua.LNumber); ok && float64(number) >= 1 && float64(number) <= float64(length) && float64(number) == float64(int(number)) {
				return
			}
			named = append(named, keyText(key)+" = "+describe(L, item, depth+1))
		})
		sort.Strings(named)
		return "{ " + strings.Join(append(parts, named...), ", ") + " }"
	}
	if typed, ok := luaerror.From(value); ok {
		return "error " + typed.Error()
	}
	return lualib.ToString(L, value)
}

func keyText(key lua.LValue) string {
	if text, ok := key.(lua.LString); ok {
		return string(text)
	}
	return "[" + lua.LVAsString(key) + "]"
}

// fail raises an assertion failure, with the optional message argument.
func fail(L *lua.LState, messageIndex int, format string, arguments ...any) {
	text := fmt.Sprintf(format, arguments...)
	if message, ok := L.Get(messageIndex).(lua.LString); ok && message != "" {
		text = string(message) + ": " + text
	}
	L.RaiseError("%s", text)
}

func assertEqual(L *lua.LState) int {
	actual, expected := L.Get(2), L.Get(3)
	if !equalValues(actual, expected, 0) {
		fail(L, 4, "expected %s, got %s", describe(L, expected, 0), describe(L, actual, 0))
	}
	return 0
}

func assertContains(L *lua.LState) int {
	haystack, needle := L.Get(2), L.Get(3)
	switch typed := haystack.(type) {
	case lua.LString:
		text, ok := needle.(lua.LString)
		if !ok {
			fail(L, 4, "a string contains strings, got %s", describe(L, needle, 0))
		}
		if !strings.Contains(string(typed), string(text)) {
			fail(L, 4, "%s does not contain %s", describe(L, haystack, 0), describe(L, needle, 0))
		}
	case *lua.LTable:
		found := false
		typed.ForEach(func(_, value lua.LValue) {
			found = found || equalValues(value, needle, 0)
		})
		if !found {
			fail(L, 4, "%s does not contain %s", describe(L, haystack, 0), describe(L, needle, 0))
		}
	default:
		fail(L, 4, "t:contains needs a string or a table, got %s", describe(L, haystack, 0))
	}
	return 0
}

func assertTruthy(L *lua.LState) int {
	if !lua.LVAsBool(L.Get(2)) {
		fail(L, 3, "expected a true value, got %s", describe(L, L.Get(2), 0))
	}
	return 0
}

// assertRaises calls body and returns its error, which must carry code.
func assertRaises(L *lua.LState) int {
	code := L.CheckString(2)
	body := L.CheckFunction(3)
	L.Push(body)
	err := L.PCall(0, 0, nil)
	if err == nil {
		fail(L, 4, "expected an error %s, nothing was raised", code)
	}
	typed, ok := luaerror.FromAPIError(err)
	if !ok {
		fail(L, 4, "expected an error %s, got %s", code, failureText(err))
	}
	if typed.Code != code {
		fail(L, 4, "expected an error %s, got %s", code, typed.Error())
	}
	L.Push(luaerror.Value(L, typed))
	return 1
}
