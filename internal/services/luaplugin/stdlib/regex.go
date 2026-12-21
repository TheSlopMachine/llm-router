package stdlib

import (
	"regexp"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// regexCacheSize bounds the compiled patterns kept per state.
const regexCacheSize = 256

type regexCache struct {
	patterns map[string]*regexp.Regexp
	order    []string
}

func (c *regexCache) get(source string) (*regexp.Regexp, error) {
	if pattern, ok := c.patterns[source]; ok {
		return pattern, nil
	}
	pattern, err := regexp.Compile(source)
	if err != nil {
		return nil, err
	}
	if len(c.order) >= regexCacheSize {
		delete(c.patterns, c.order[0])
		c.order = c.order[1:]
	}
	c.patterns[source] = pattern
	c.order = append(c.order, source)
	return pattern, nil
}

func checkPattern(L *lua.LState) *regexp.Regexp {
	userdata := L.CheckUserData(1)
	pattern, ok := userdata.Value.(*regexp.Regexp)
	if !ok {
		L.ArgError(1, "regex pattern expected")
	}
	return pattern
}

func matchTable(L *lua.LState, pattern *regexp.Regexp, text string, location []int) *lua.LTable {
	result := L.NewTable()
	result.RawSetString("start", lua.LNumber(location[0]+1))
	result.RawSetString("stop", lua.LNumber(location[1]))
	result.RawSetString("text", lua.LString(text[location[0]:location[1]]))
	groups := L.NewTable()
	named := L.NewTable()
	names := pattern.SubexpNames()
	for i := 1; i < len(location)/2; i++ {
		var value lua.LValue = luavalue.NullValue(L)
		if location[2*i] >= 0 {
			value = lua.LString(text[location[2*i]:location[2*i+1]])
		}
		groups.RawSetInt(i, value)
		if names[i] != "" && value != luavalue.NullValue(L) {
			named.RawSetString(names[i], value)
		}
	}
	result.RawSetString("groups", groups)
	result.RawSetString("named", named)
	return result
}

func patternMetatable(L *lua.LState) *lua.LTable {
	const key = "stdlib.regex.pattern"
	if table, ok := L.G.Registry.RawGetString(key).(*lua.LTable); ok {
		return table
	}
	methods := L.NewTable()
	function(L, methods, "test", func(L *lua.LState) int {
		L.Push(lua.LBool(checkPattern(L).MatchString(L.CheckString(2))))
		return 1
	})
	function(L, methods, "match", func(L *lua.LState) int {
		pattern := checkPattern(L)
		text := L.CheckString(2)
		location := pattern.FindStringSubmatchIndex(text)
		if location == nil {
			L.Push(lua.LNil)
			return 1
		}
		if len(location) == 2 {
			L.Push(lua.LString(text[location[0]:location[1]]))
			return 1
		}
		for i := 1; i < len(location)/2; i++ {
			if location[2*i] < 0 {
				L.Push(lua.LNil)
			} else {
				L.Push(lua.LString(text[location[2*i]:location[2*i+1]]))
			}
		}
		return len(location)/2 - 1
	})
	function(L, methods, "find", func(L *lua.LState) int {
		pattern := checkPattern(L)
		text := L.CheckString(2)
		location := pattern.FindStringSubmatchIndex(text)
		if location == nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(matchTable(L, pattern, text, location))
		return 1
	})
	function(L, methods, "find_all", func(L *lua.LState) int {
		pattern := checkPattern(L)
		text := L.CheckString(2)
		limit := L.OptInt(3, -1)
		matches := L.NewTable()
		for i, location := range pattern.FindAllStringSubmatchIndex(text, limit) {
			matches.RawSetInt(i+1, matchTable(L, pattern, text, location))
		}
		luavalue.SetShape(L, matches, luavalue.ShapeArray)
		L.Push(matches)
		return 1
	})
	function(L, methods, "replace", func(L *lua.LState) int {
		pattern := checkPattern(L)
		text := L.CheckString(2)
		switch replacement := L.Get(3).(type) {
		case lua.LString:
			pushString(L, pattern.ReplaceAllString(text, string(replacement)))
		case *lua.LFunction:
			var output strings.Builder
			last := 0
			for _, location := range pattern.FindAllStringSubmatchIndex(text, -1) {
				output.WriteString(text[last:location[0]])
				L.Push(replacement)
				L.Push(matchTable(L, pattern, text, location))
				L.Call(1, 1)
				value := L.Get(-1)
				L.Pop(1)
				switch typed := value.(type) {
				case lua.LString:
					output.WriteString(string(typed))
				case *lua.LNilType:
					output.WriteString(text[location[0]:location[1]])
				default:
					L.RaiseError("regex replace: the function must return a string, got a %s", value.Type().String())
				}
				last = location[1]
			}
			output.WriteString(text[last:])
			pushString(L, output.String())
		default:
			L.ArgError(3, "string or function expected")
		}
		return 1
	})
	function(L, methods, "split", func(L *lua.LState) int {
		pattern := checkPattern(L)
		text := L.CheckString(2)
		limit := L.OptInt(3, -1)
		parts := L.NewTable()
		for i, part := range pattern.Split(text, limit) {
			parts.RawSetInt(i+1, lua.LString(part))
		}
		luavalue.SetShape(L, parts, luavalue.ShapeArray)
		L.Push(parts)
		return 1
	})
	metatable := L.NewTable()
	metatable.RawSetString("__index", methods)
	metatable.RawSetString("__metatable", lua.LFalse)
	L.G.Registry.RawSetString(key, metatable)
	return metatable
}

// OpenRegex builds the regex module.
func OpenRegex(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	cache := &regexCache{patterns: map[string]*regexp.Regexp{}}
	function(L, module, "compile", func(L *lua.LState) int {
		source := L.CheckString(1)
		options := luavalue.CheckOptions(L, L.Get(2), "regex.compile", "case_insensitive", "multiline", "dot_all")
		flags := ""
		if options.Bool("case_insensitive", false) {
			flags += "i"
		}
		if options.Bool("multiline", false) {
			flags += "m"
		}
		if options.Bool("dot_all", false) {
			flags += "s"
		}
		if flags != "" {
			source = "(?" + flags + ")" + source
		}
		pattern, err := cache.get(source)
		if err != nil {
			L.RaiseError("regex.compile: %s", err.Error())
		}
		userdata := L.NewUserData()
		userdata.Value = pattern
		userdata.Metatable = patternMetatable(L)
		L.Push(userdata)
		return 1
	})
	return module
}
