package stdlib

import (
	"crypto/rand"
	"math/big"
	"strings"
	"unicode/utf8"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

const defaultAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// textBuffer is the Go value behind text.buffer().
type textBuffer struct {
	builder strings.Builder
}

// LuaSize reports the buffer to the memory walk.
func (b *textBuffer) LuaSize() int64 { return int64(b.builder.Cap()) }

func checkBuffer(L *lua.LState) *textBuffer {
	userdata := L.CheckUserData(1)
	buffer, ok := userdata.Value.(*textBuffer)
	if !ok {
		L.ArgError(1, "text buffer expected")
	}
	return buffer
}

func valueText(L *lua.LState, index int) string {
	switch value := L.Get(index).(type) {
	case lua.LString:
		return string(value)
	case lua.LNumber:
		return lualib.FormatNumber(float64(value))
	default:
		L.ArgError(index, "string expected, got "+value.Type().String())
		return ""
	}
}

func bufferMetatable(L *lua.LState) *lua.LTable {
	const key = "stdlib.text.buffer"
	if table, ok := L.G.Registry.RawGetString(key).(*lua.LTable); ok {
		return table
	}
	methods := L.NewTable()
	function(L, methods, "add", func(L *lua.LState) int {
		buffer := checkBuffer(L)
		for i := 2; i <= L.GetTop(); i++ {
			text := valueText(L, i)
			L.AccountBytes(int64(len(text)))
			buffer.builder.WriteString(text)
		}
		L.Push(L.Get(1))
		return 1
	})
	function(L, methods, "add_line", func(L *lua.LState) int {
		buffer := checkBuffer(L)
		text := ""
		if L.GetTop() >= 2 {
			text = valueText(L, 2)
		}
		L.AccountBytes(int64(len(text)) + 1)
		buffer.builder.WriteString(text)
		buffer.builder.WriteByte('\n')
		L.Push(L.Get(1))
		return 1
	})
	function(L, methods, "length", func(L *lua.LState) int {
		L.Push(lua.LNumber(checkBuffer(L).builder.Len()))
		return 1
	})
	function(L, methods, "result", func(L *lua.LState) int {
		pushString(L, checkBuffer(L).builder.String())
		return 1
	})
	function(L, methods, "clear", func(L *lua.LState) int {
		checkBuffer(L).builder = strings.Builder{}
		L.Push(L.Get(1))
		return 1
	})
	metatable := L.NewTable()
	metatable.RawSetString("__index", methods)
	metatable.RawSetString("__metatable", lua.LFalse)
	L.G.Registry.RawSetString(key, metatable)
	return metatable
}

// RandomString returns a cryptographic random string over alphabet.
func RandomString(length int, alphabet string) (string, error) {
	limit := big.NewInt(int64(len(alphabet)))
	output := make([]byte, length)
	for i := range output {
		index, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		output[i] = alphabet[index.Int64()]
	}
	return string(output), nil
}

// OpenText builds the text module.
func OpenText(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "trim", func(L *lua.LState) int {
		pushString(L, strings.TrimSpace(L.CheckString(1)))
		return 1
	})
	function(L, module, "split", func(L *lua.LState) int {
		value := L.CheckString(1)
		separator := L.CheckString(2)
		options := luavalue.CheckOptions(L, L.Get(3), "text.split", "limit", "plain")
		limit := options.Integer("limit", -1, 1, 1<<30)
		plain := options.Bool("plain", false)
		parts := L.NewTable()
		if separator == "" {
			L.ArgError(2, "separator must not be empty")
		}
		if plain {
			pieces := strings.SplitN(value, separator, limit)
			for i, piece := range pieces {
				parts.RawSetInt(i+1, lua.LString(piece))
			}
		} else {
			splitPattern(L, value, separator, limit, parts)
		}
		luavalue.SetShape(L, parts, luavalue.ShapeArray)
		L.Push(parts)
		return 1
	})
	function(L, module, "join", func(L *lua.LState) int {
		parts := L.CheckTable(1)
		separator := ""
		if L.GetTop() >= 2 {
			separator = L.CheckString(2)
		}
		items := luavalue.StringArray(L, parts, "text.join")
		pushString(L, strings.Join(items, separator))
		return 1
	})
	function(L, module, "starts_with", func(L *lua.LState) int {
		L.Push(lua.LBool(strings.HasPrefix(L.CheckString(1), L.CheckString(2))))
		return 1
	})
	function(L, module, "ends_with", func(L *lua.LState) int {
		L.Push(lua.LBool(strings.HasSuffix(L.CheckString(1), L.CheckString(2))))
		return 1
	})
	function(L, module, "contains", func(L *lua.LState) int {
		L.Push(lua.LBool(strings.Contains(L.CheckString(1), L.CheckString(2))))
		return 1
	})
	function(L, module, "lines", func(L *lua.LState) int {
		value := L.CheckString(1)
		position := 0
		L.Push(L.NewFunction(func(L *lua.LState) int {
			if position >= len(value) {
				return 0
			}
			end := strings.IndexByte(value[position:], '\n')
			var line string
			if end < 0 {
				line = value[position:]
				position = len(value)
			} else {
				line = value[position : position+end]
				position += end + 1
			}
			L.Push(lua.LString(strings.TrimSuffix(line, "\r")))
			return 1
		}))
		return 1
	})
	pad := func(left bool) lua.LGFunction {
		return func(L *lua.LState) int {
			value := L.CheckString(1)
			width := L.CheckInt(2)
			fill := " "
			if L.GetTop() >= 3 {
				fill = L.CheckString(3)
			}
			if fill == "" {
				L.ArgError(3, "fill must not be empty")
			}
			if len(value) >= width {
				L.Push(lua.LString(value))
				return 1
			}
			L.CheckAllocation(int64(width))
			padding := strings.Repeat(fill, (width-len(value))/len(fill)+1)[:width-len(value)]
			if left {
				pushString(L, padding+value)
			} else {
				pushString(L, value+padding)
			}
			return 1
		}
	}
	function(L, module, "pad_left", pad(true))
	function(L, module, "pad_right", pad(false))
	function(L, module, "truncate", func(L *lua.LState) int {
		value := L.CheckString(1)
		limit := L.CheckInt(2)
		if limit < 0 {
			L.ArgError(2, "must not be negative")
		}
		if len(value) <= limit {
			L.Push(lua.LString(value))
			return 1
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		L.Push(lua.LString(value[:cut]))
		return 1
	})
	function(L, module, "template", func(L *lua.LState) int {
		pattern := L.CheckString(1)
		variables := L.OptTable(2, L.NewTable())
		var output strings.Builder
		for i := 0; i < len(pattern); i++ {
			if pattern[i] != '{' {
				output.WriteByte(pattern[i])
				continue
			}
			end := strings.IndexByte(pattern[i:], '}')
			if end < 0 {
				output.WriteString(pattern[i:])
				break
			}
			name := pattern[i+1 : i+end]
			value := variables.RawGetString(name)
			if value == lua.LNil {
				L.RaiseError("text.template: missing variable %q", name)
			}
			output.WriteString(lualib.ToString(L, value))
			i += end
		}
		pushString(L, output.String())
		return 1
	})
	function(L, module, "slug", func(L *lua.LState) int {
		pushString(L, Slug(L.CheckString(1)))
		return 1
	})
	function(L, module, "random", func(L *lua.LState) int {
		length := L.CheckInt(1)
		if length < 1 || length > 4096 {
			L.ArgError(1, "length must be from 1 to 4096")
		}
		alphabet := defaultAlphabet
		if L.GetTop() >= 2 {
			alphabet = L.CheckString(2)
		}
		if alphabet == "" || len(alphabet) > 256 {
			L.ArgError(2, "alphabet must hold 1 to 256 bytes")
		}
		value, err := RandomString(length, alphabet)
		if err != nil {
			L.RaiseError("text.random: %s", err.Error())
		}
		L.Push(lua.LString(value))
		return 1
	})
	function(L, module, "buffer", func(L *lua.LState) int {
		userdata := L.NewUserData()
		userdata.Value = &textBuffer{}
		userdata.Metatable = bufferMetatable(L)
		L.Push(userdata)
		return 1
	})
	return module
}

// Slug lowercases ASCII words and joins them with '-'.
func Slug(value string) string {
	var output strings.Builder
	pendingDash := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		case c >= 'A' && c <= 'Z':
			c += 32
		default:
			pendingDash = output.Len() > 0
			continue
		}
		if pendingDash {
			output.WriteByte('-')
			pendingDash = false
		}
		output.WriteByte(c)
	}
	return output.String()
}

// splitPattern splits value on a Lua pattern through string.find.
func splitPattern(L *lua.LState, value, separator string, limit int, parts *lua.LTable) {
	find := L.GetField(L.GetGlobal("string"), "find")
	index := 1
	position := 1
	for limit < 0 || index < limit {
		L.Push(find)
		L.Push(lua.LString(value))
		L.Push(lua.LString(separator))
		L.Push(lua.LNumber(position))
		L.Call(3, 2)
		start, startOK := L.Get(-2).(lua.LNumber)
		stop, _ := L.Get(-1).(lua.LNumber)
		L.Pop(2)
		if !startOK || int(start) > len(value) {
			break
		}
		if int(stop) < int(start) {
			L.RaiseError("text.split: separator pattern matches an empty string")
		}
		parts.RawSetInt(index, lua.LString(value[position-1:int(start)-1]))
		index++
		position = int(stop) + 1
	}
	parts.RawSetInt(index, lua.LString(value[position-1:]))
}
