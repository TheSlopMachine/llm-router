package luaplugin

import (
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// ctxMembers caches the member values of one ctx object.
type ctxMembers struct {
	values map[string]lua.LValue
}

// ctxValue returns the ctx object of the call.
func (inv *invocation) ctxValue() lua.LValue {
	if inv.ctxValueCache != nil {
		return inv.ctxValueCache
	}
	L := inv.sb.L
	members := &ctxMembers{values: map[string]lua.LValue{}}
	userdata := L.NewUserData()
	userdata.Value = members
	metatable := L.NewTable()
	metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
		name := L.CheckString(2)
		if value, ok := members.values[name]; ok {
			L.Push(value)
			return 1
		}
		value := inv.ctxMember(name)
		members.values[name] = value
		L.Push(value)
		return 1
	}))
	metatable.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
		L.RaiseError("ctx is read-only")
		return 0
	}))
	metatable.RawSetString("__metatable", lua.LFalse)
	userdata.Metatable = metatable
	inv.ctxValueCache = userdata
	return userdata
}

func (inv *invocation) method(function lua.LGFunction) lua.LValue {
	return inv.sb.L.NewFunction(function)
}

// hasService reports whether the call kind carries a service.
func (inv *invocation) hasService(service string) bool {
	switch service {
	case "attempt":
		return inv.kind != kindLifecycle && inv.kind != kindProxyFetch
	case "credentials", "events", "usage":
		return inv.kind != kindProxyFetch && inv.providerKey != ""
	case "jobs":
		return inv.kind != kindTest && inv.kind != kindProxyFetch && inv.providerKey != ""
	case "proxies":
		return inv.kind != kindProxyFetch && inv.provider != nil && inv.provider.Proxy != nil
	case "docker":
		return inv.kind != kindProxyFetch && inv.record.Descriptor != nil && inv.record.Descriptor.Manifest.Docker != nil
	case "blobs":
		inv.service.wiringMu.RLock()
		present := inv.service.blobStore != nil
		inv.service.wiringMu.RUnlock()
		return present
	}
	return true
}

func (inv *invocation) ctxMember(name string) lua.LValue {
	L := inv.sb.L
	switch name {
	case "kind":
		return lua.LString(inv.kind)
	case "plugin":
		table := L.NewTable()
		table.RawSetString("id", lua.LString(inv.record.ID))
		table.RawSetString("version", lua.LString(inv.record.Version))
		return luavalue.Freeze(L, table, "ctx.plugin")
	case "provider":
		if inv.providerKey == "" || inv.pluginLevel {
			return lua.LNil
		}
		table := L.NewTable()
		table.RawSetString("id", lua.LString(inv.providerID()))
		table.RawSetString("key", lua.LString(inv.providerKey))
		table.RawSetString("settings", luavalue.FromGo(L, inv.settings))
		return table
	case "route":
		if inv.route == nil {
			return lua.LNil
		}
		table := L.NewTable()
		table.RawSetString("model_id", lua.LString(inv.route.ModelID))
		table.RawSetString("family", lua.LString(inv.route.Family))
		table.RawSetString("handler", lua.LString(inv.route.Handler))
		if inv.route.TokenID != "" {
			table.RawSetString("token_id", lua.LString(inv.route.TokenID))
		}
		table.RawSetString("origin", lua.LString(inv.route.Origin))
		return table
	case "session":
		if inv.session == nil {
			return lua.LNil
		}
		table := L.NewTable()
		table.RawSetString("id", lua.LString(inv.session.ID))
		table.RawSetString("cache_key", lua.LString(inv.session.CacheKey))
		return table
	case "event":
		if inv.event == nil {
			return lua.LNil
		}
		return luavalue.FromGo(L, inv.event)
	case "locale":
		return lua.LString(inv.locale)
	case "cancelled":
		return inv.method(func(L *lua.LState) int {
			L.Push(lua.LBool(inv.ctx.Err() != nil))
			return 1
		})
	case "deadline":
		return inv.method(func(L *lua.LState) int {
			deadline, ok := inv.ctx.Deadline()
			if !ok {
				L.Push(lua.LNumber(0))
				return 1
			}
			left := time.Until(deadline).Seconds()
			if left < 0 {
				left = 0
			}
			L.Push(lua.LNumber(left))
			return 1
		})
	case "t":
		return inv.method(func(L *lua.LState) int {
			key := L.CheckString(2)
			L.Push(lua.LString(inv.sb.translate(key, L.Get(3), inv.locale)))
			return 1
		})
	case "http":
		return inv.defaultClient()
	case "storage":
		return inv.method(inv.luaStorage)
	case "cache":
		return inv.cacheValue()
	case "lock":
		return inv.method(inv.luaLock)
	case "log":
		return inv.logValue()
	}
	if !inv.hasService(name) {
		return lua.LNil
	}
	switch name {
	case "attempt":
		return inv.method(inv.luaAttempt)
	case "credentials":
		return inv.credentialsValue()
	case "proxies":
		return inv.proxiesValue()
	case "docker":
		return inv.dockerValue()
	case "events":
		return inv.eventsValue()
	case "jobs":
		return inv.jobsValue()
	case "usage":
		return inv.usageValue()
	case "blobs":
		return inv.blobsValue()
	}
	return lua.LNil
}
