package lualib

import (
	"math"
	"strconv"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// checkString accepts strings and numbers, like luaL_checklstring.
func checkString(L *lua.LState, index int) string {
	switch value := L.Get(index).(type) {
	case lua.LString:
		return string(value)
	case lua.LNumber:
		return FormatNumber(float64(value))
	default:
		L.TypeError(index, lua.LTString)
		return ""
	}
}

func optString(L *lua.LState, index int, fallback string) string {
	if L.Get(index) == lua.LNil {
		return fallback
	}
	return checkString(L, index)
}

// checkInteger reads an integer argument, truncating like lua_tointeger.
func checkInteger(L *lua.LState, index int) int {
	return int(L.CheckNumber(index))
}

func optInteger(L *lua.LState, index int, fallback int) int {
	if L.Get(index) == lua.LNil {
		return fallback
	}
	return checkInteger(L, index)
}

// relativePosition turns a negative string position into one from the end.
func relativePosition(position, length int) int {
	if position < 0 {
		position += length + 1
	}
	if position < 0 {
		return 0
	}
	return position
}

// runMatcher converts matcher faults into Lua errors.
func (r *Runtime) runMatcher(L *lua.LState, body func()) {
	var fault *patternError
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				if typed, ok := recovered.(*patternError); ok {
					fault = typed
					return
				}
				panic(recovered)
			}
		}()
		body()
	}()
	if fault != nil {
		L.RaiseError("%s", fault.message)
	}
}

func (r *Runtime) tick(L *lua.LState) func() {
	return func() { r.checkCancelled(L) }
}

func pushCapture(L *lua.LState, value captureValue) {
	if value.isPosition {
		L.Push(lua.LNumber(value.position))
		return
	}
	L.Push(lua.LString(value.text))
}

func (r *Runtime) stringFindAux(L *lua.LState, find bool) int {
	source := checkString(L, 1)
	pattern := checkString(L, 2)
	init := relativePosition(optInteger(L, 3, 1), len(source)) - 1
	if init < 0 {
		init = 0
	} else if init > len(source) {
		init = len(source)
	}
	if find && (L.ToBool(4) || !hasSpecials(pattern)) {
		index := strings.Index(source[init:], pattern)
		if index < 0 {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(init + index + 1))
		L.Push(lua.LNumber(init + index + len(pattern)))
		return 2
	}
	results := 0
	r.runMatcher(L, func() {
		m := newMatcher(source, pattern, r.tick(L))
		anchor := len(pattern) > 0 && pattern[0] == '^'
		start := 0
		if anchor {
			start = 1
		}
		s := init
		for {
			m.reset()
			end := m.match(s, start)
			if end >= 0 {
				r.reserveValues(L, m.captureCount(!find)+2)
				if find {
					L.Push(lua.LNumber(s + 1))
					L.Push(lua.LNumber(end))
					for i := 0; i < m.captureCount(false); i++ {
						pushCapture(L, m.capture(i, s, end))
					}
					results = 2 + m.captureCount(false)
					return
				}
				count := m.captureCount(true)
				for i := 0; i < count; i++ {
					pushCapture(L, m.capture(i, s, end))
				}
				results = count
				return
			}
			s++
			if anchor || s > len(source) {
				break
			}
		}
		L.Push(lua.LNil)
		results = 1
	})
	return results
}

func (r *Runtime) stringFind(L *lua.LState) int  { return r.stringFindAux(L, true) }
func (r *Runtime) stringMatch(L *lua.LState) int { return r.stringFindAux(L, false) }

func (r *Runtime) stringGmatch(L *lua.LState) int {
	source := checkString(L, 1)
	pattern := checkString(L, 2)
	position := 0
	iterator := func(L *lua.LState) int {
		results := 0
		r.runMatcher(L, func() {
			m := newMatcher(source, pattern, r.tick(L))
			for s := position; s <= len(source); s++ {
				m.reset()
				end := m.match(s, 0)
				if end < 0 {
					continue
				}
				next := end
				if end == s {
					next = end + 1
				}
				position = next
				count := m.captureCount(true)
				r.reserveValues(L, count)
				for i := 0; i < count; i++ {
					pushCapture(L, m.capture(i, s, end))
				}
				results = count
				return
			}
			position = len(source) + 1
		})
		return results
	}
	L.Push(L.NewFunction(iterator))
	return 1
}

func (r *Runtime) stringGsub(L *lua.LState) int {
	source := checkString(L, 1)
	pattern := checkString(L, 2)
	replacement := L.Get(3)
	switch replacement.Type() {
	case lua.LTNumber, lua.LTString, lua.LTTable, lua.LTFunction:
	default:
		L.ArgError(3, "string/function/table expected")
	}
	maxReplacements := optInteger(L, 4, len(source)+1)
	var output strings.Builder
	count := 0
	r.runMatcher(L, func() {
		m := newMatcher(source, pattern, r.tick(L))
		anchor := len(pattern) > 0 && pattern[0] == '^'
		start := 0
		if anchor {
			start = 1
		}
		s := 0
		for count < maxReplacements {
			m.reset()
			end := m.match(s, start)
			if end >= 0 {
				count++
				r.addReplacement(L, m, &output, s, end, replacement)
			}
			switch {
			case end >= 0 && end > s:
				s = end
			case s < len(source):
				output.WriteByte(source[s])
				s++
			default:
				s = len(source) + 1
			}
			if s > len(source) || anchor {
				break
			}
		}
		if s < len(source) {
			output.WriteString(source[s:])
		}
	})
	result := output.String()
	L.AccountBytes(int64(len(result)) + 16)
	L.Push(lua.LString(result))
	L.Push(lua.LNumber(count))
	return 2
}

func (r *Runtime) addReplacement(L *lua.LState, m *matcher, output *strings.Builder, s, end int, replacement lua.LValue) {
	switch typed := replacement.(type) {
	case lua.LString, lua.LNumber:
		text := ToString(L, typed)
		for i := 0; i < len(text); i++ {
			c := text[i]
			if c != patternEscape {
				output.WriteByte(c)
				continue
			}
			i++
			if i >= len(text) {
				output.WriteByte(patternEscape)
				break
			}
			c = text[i]
			switch {
			case c == '0':
				output.WriteString(m.source[s:end])
			case isDigit(c):
				value := m.capture(int(c-'1'), s, end)
				if value.isPosition {
					output.WriteString(strconv.Itoa(value.position))
				} else {
					output.WriteString(value.text)
				}
			default:
				output.WriteByte(c)
			}
		}
		r.checkOutput(L, output)
		return
	case *lua.LTable:
		value := L.GetTable(typed, captureLuaValue(m.capture(0, s, end)))
		r.writeReplacementValue(L, m, output, s, end, value)
	case *lua.LFunction:
		count := m.captureCount(true)
		r.reserveValues(L, count+1)
		L.Push(typed)
		for i := 0; i < count; i++ {
			pushCapture(L, m.capture(i, s, end))
		}
		r.RouterCall(L, count, 1)
		value := L.Get(-1)
		L.Pop(1)
		r.writeReplacementValue(L, m, output, s, end, value)
	}
}

func captureLuaValue(value captureValue) lua.LValue {
	if value.isPosition {
		return lua.LNumber(value.position)
	}
	return lua.LString(value.text)
}

func (r *Runtime) writeReplacementValue(L *lua.LState, m *matcher, output *strings.Builder, s, end int, value lua.LValue) {
	switch typed := value.(type) {
	case *lua.LNilType:
		output.WriteString(m.source[s:end])
	case lua.LBool:
		if !bool(typed) {
			output.WriteString(m.source[s:end])
			return
		}
		L.RaiseError("invalid replacement value (a %s)", value.Type().String())
	case lua.LString:
		output.WriteString(string(typed))
	case lua.LNumber:
		output.WriteString(FormatNumber(float64(typed)))
	default:
		L.RaiseError("invalid replacement value (a %s)", value.Type().String())
	}
	r.checkOutput(L, output)
}

// checkOutput keeps a growing result inside the memory limit.
func (r *Runtime) checkOutput(L *lua.LState, output *strings.Builder) {
	if output.Len() >= 1<<20 && output.Len()%(1<<20) < 4096 {
		L.CheckAllocation(int64(output.Len()))
	}
}

func (r *Runtime) stringRep(L *lua.LState) int {
	text := checkString(L, 1)
	count := checkInteger(L, 2)
	separator := optString(L, 3, "")
	if count <= 0 {
		L.Push(lua.LString(""))
		return 1
	}
	size := float64(len(text))*float64(count) + float64(len(separator))*float64(count-1)
	if size > float64(math.MaxInt32)*4 {
		L.RaiseError("resulting string too large")
	}
	L.CheckAllocation(int64(size))
	var output strings.Builder
	output.Grow(int(size))
	for i := 0; i < count; i++ {
		if i > 0 {
			output.WriteString(separator)
		}
		output.WriteString(text)
	}
	L.AccountBytes(int64(size) + 16)
	L.Push(lua.LString(output.String()))
	return 1
}

func (r *Runtime) stringByte(L *lua.LState) int {
	text := checkString(L, 1)
	start := relativePosition(optInteger(L, 2, 1), len(text))
	end := relativePosition(optInteger(L, 3, start), len(text))
	if start <= 0 {
		start = 1
	}
	if end > len(text) {
		end = len(text)
	}
	if start > end {
		return 0
	}
	count := end - start + 1
	r.reserveValues(L, count)
	for i := start - 1; i < end; i++ {
		L.Push(lua.LNumber(text[i]))
	}
	return count
}

func (r *Runtime) stringChar(L *lua.LState) int {
	top := L.GetTop()
	output := make([]byte, top)
	for i := 1; i <= top; i++ {
		value := checkInteger(L, i)
		if value < 0 || value > 255 {
			L.ArgError(i, "invalid value")
		}
		output[i-1] = byte(value)
	}
	L.AccountBytes(int64(len(output)) + 16)
	L.Push(lua.LString(output))
	return 1
}
