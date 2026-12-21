package stdlib

import (
	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// OpenJSON builds the json module.
func OpenJSON(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "encode", func(L *lua.LState) int {
		value := L.Get(1)
		options := luavalue.CheckOptions(L, L.Get(2), "json.encode", "pretty", "sort_keys")
		encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{
			Pretty:   options.Bool("pretty", false),
			SortKeys: options.Bool("sort_keys", false),
		})
		if err != nil {
			L.RaiseError("json.encode: %s", err.Error())
		}
		pushString(L, string(encoded))
		return 1
	})
	function(L, module, "decode", func(L *lua.LState) int {
		text := L.CheckString(1)
		value, err := luavalue.Decode(L, []byte(text))
		if err != nil {
			L.RaiseError("json.decode: %s", err.Error())
		}
		L.Push(value)
		return 1
	})
	function(L, module, "array", func(L *lua.LState) int {
		table := tableArgument(L, 1)
		luavalue.SetShape(L, table, luavalue.ShapeArray)
		L.Push(table)
		return 1
	})
	function(L, module, "object", func(L *lua.LState) int {
		table := tableArgument(L, 1)
		luavalue.SetShape(L, table, luavalue.ShapeObject)
		L.Push(table)
		return 1
	})
	module.RawSetString("null", luavalue.NullValue(L))
	function(L, module, "merge", func(L *lua.LState) int {
		base := L.CheckTable(1)
		patch := L.CheckTable(2)
		L.Push(Merge(L, base, patch, 0))
		return 1
	})
	return module
}

func tableArgument(L *lua.LState, index int) *lua.LTable {
	if L.Get(index) == lua.LNil {
		return L.NewTable()
	}
	return L.CheckTable(index)
}

// Merge deep merges patch over a copy of base. json.null in patch deletes
// the key. Arrays and other values replace.
func Merge(L *lua.LState, base, patch *lua.LTable, depth int) *lua.LTable {
	if depth > luavalue.MaxDepth {
		L.RaiseError("json.merge: %s", luavalue.ErrDepth.Error())
	}
	result := L.NewTable()
	for key, value := base.Next(lua.LNil); key != lua.LNil; key, value = base.Next(key) {
		result.RawSet(key, value)
	}
	result.Metatable = base.Metatable
	for key, value := patch.Next(lua.LNil); key != lua.LNil; key, value = patch.Next(key) {
		if luavalue.IsNull(value) {
			result.RawSet(key, lua.LNil)
			continue
		}
		existing, existingIsTable := result.RawGet(key).(*lua.LTable)
		incoming, incomingIsTable := value.(*lua.LTable)
		if incomingIsTable && !isArray(incoming) {
			if !existingIsTable || isArray(existing) {
				existing = L.NewTable()
			}
			result.RawSet(key, Merge(L, existing, incoming, depth+1))
			continue
		}
		result.RawSet(key, value)
	}
	return result
}

func isArray(table *lua.LTable) bool {
	if luavalue.TableShape(table) == luavalue.ShapeArray {
		return true
	}
	return table.Len() > 0
}
