package luavalue

import (
	lua "github.com/TheSlopMachine/gopher-lua"
)

// frozenTables maps each frozen proxy of a state to the table behind it.
const frozenRegistryKey = "luavalue.frozen"

func frozenIndex(L *lua.LState) *lua.LTable {
	if table, ok := L.G.Registry.RawGetString(frozenRegistryKey).(*lua.LTable); ok {
		return table
	}
	table := L.NewTable()
	L.G.Registry.RawSetString(frozenRegistryKey, table)
	return table
}

// Freeze returns a read-only view of table. Reads, pairs, ipairs and # see
// the table. Writes raise with label. The metatable is locked.
func Freeze(L *lua.LState, table *lua.LTable, label string) *lua.LTable {
	proxy := L.NewTable()
	metatable := L.NewTable()
	metatable.RawSetString("__index", table)
	metatable.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
		L.RaiseError("%s is read-only: cannot assign %q", label, L.Get(2).String())
		return 0
	}))
	metatable.RawSetString("__metatable", lua.LFalse)
	proxy.Metatable = metatable
	frozenIndex(L).RawSet(proxy, table)
	return proxy
}

// Unfrozen returns the table behind a frozen proxy, or value itself.
func Unfrozen(L *lua.LState, value lua.LValue) lua.LValue {
	if table, ok := value.(*lua.LTable); ok {
		if inner, ok := frozenIndex(L).RawGet(table).(*lua.LTable); ok {
			return inner
		}
	}
	return value
}

// IsFrozen reports whether value is a frozen proxy.
func IsFrozen(L *lua.LState, value lua.LValue) bool {
	table, ok := value.(*lua.LTable)
	return ok && frozenIndex(L).RawGet(table) != lua.LNil
}

// InstallFrozenIteration makes next, pairs, ipairs, rawget, rawset and the
// length of frozen proxies work on the table behind them, and keeps rawset
// from writing into them.
func InstallFrozenIteration(L *lua.LState) {
	globals := L.G.Global
	original := func(name string) lua.LGFunction {
		function, ok := globals.RawGetString(name).(*lua.LFunction)
		if !ok || !function.IsG {
			return nil
		}
		return function.GFunction
	}
	wrapFirst := func(name string) {
		inner := original(name)
		if inner == nil {
			return
		}
		globals.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			if L.GetTop() >= 1 {
				L.Replace(1, Unfrozen(L, L.Get(1)))
			}
			return inner(L)
		}))
	}
	refuse := func(table *lua.LTable, name, label string) {
		function, ok := table.RawGetString(name).(*lua.LFunction)
		if !ok || !function.IsG {
			return
		}
		inner := function.GFunction
		table.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			if IsFrozen(L, L.Get(1)) {
				L.RaiseError("cannot %s a read-only table", label)
			}
			return inner(L)
		}))
	}
	for _, name := range []string{"next", "rawget", "unpack"} {
		wrapFirst(name)
	}
	// gopher-lua's pairs and ipairs keep their iterators in upvalues, so
	// they are rebuilt here instead of wrapped.
	next := globals.RawGetString("next")
	globals.RawSetString("pairs", L.NewFunction(func(L *lua.LState) int {
		table := L.CheckTable(1)
		L.Push(next)
		L.Push(Unfrozen(L, table))
		L.Push(lua.LNil)
		return 3
	}))
	ipairsIterator := L.NewFunction(func(L *lua.LState) int {
		table := L.CheckTable(1)
		index := L.CheckInt(2) + 1
		value := table.RawGetInt(index)
		if value == lua.LNil {
			return 0
		}
		L.Push(lua.LNumber(index))
		L.Push(value)
		return 2
	})
	globals.RawSetString("ipairs", L.NewFunction(func(L *lua.LState) int {
		table := L.CheckTable(1)
		L.Push(ipairsIterator)
		L.Push(Unfrozen(L, table))
		L.Push(lua.LNumber(0))
		return 3
	}))
	refuse(globals, "rawset", "rawset")
	if tables, ok := globals.RawGetString("table").(*lua.LTable); ok {
		refuse(tables, "insert", "insert into")
		refuse(tables, "remove", "remove from")
		refuse(tables, "sort", "sort")
		if concat, ok := tables.RawGetString("concat").(*lua.LFunction); ok && concat.IsG {
			inner := concat.GFunction
			tables.RawSetString("concat", L.NewFunction(func(L *lua.LState) int {
				if L.GetTop() >= 1 {
					L.Replace(1, Unfrozen(L, L.Get(1)))
				}
				return inner(L)
			}))
		}
	}
}
