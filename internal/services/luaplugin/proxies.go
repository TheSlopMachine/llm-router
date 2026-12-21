package luaplugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// Proxy pick limits.
const (
	maxPickLimit       = 50
	defaultPickTimeout = 60 * time.Second
	maxPickTimeout     = 15 * time.Minute
)

// proxyExit is one exit handed to a plugin. The plugin sees only the id and
// the country, never the address.
type proxyExit struct {
	id      string
	url     string
	country string
}

// exitID names an exit without revealing its address.
func exitID(proxyURL string) string {
	sum := sha256.Sum256([]byte(proxyURL))
	return "exit_" + hex.EncodeToString(sum[:8])
}

const proxyExitMetatableKey = "luaplugin.proxy_exit"

// exitValue returns the Lua object of an exit and remembers it for the
// call, so ids passed back in exclude lists resolve.
func (inv *invocation) exitValue(exit *proxyExit) lua.LValue {
	if exit.id == "" {
		exit.id = exitID(exit.url)
	}
	if known, ok := inv.exits[exit.id]; ok {
		exit = known
	} else {
		inv.exits[exit.id] = exit
	}
	L := inv.sb.L
	userdata := L.NewUserData()
	userdata.Value = exit
	metatable, ok := L.G.Registry.RawGetString(proxyExitMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			exit := L.CheckUserData(1).Value.(*proxyExit)
			switch L.CheckString(2) {
			case "id":
				L.Push(lua.LString(exit.id))
			case "country":
				if exit.country == "" {
					L.Push(lua.LNil)
				} else {
					L.Push(lua.LString(exit.country))
				}
			default:
				L.Push(lua.LNil)
			}
			return 1
		}))
		metatable.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
			L.RaiseError("a proxy exit is read-only")
			return 0
		}))
		metatable.RawSetString("__tostring", L.NewFunction(func(L *lua.LState) int {
			exit := L.CheckUserData(1).Value.(*proxyExit)
			L.Push(lua.LString("exit " + exit.id))
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(proxyExitMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

// proxyPool returns the pool choice of the call's provider: "" for direct.
func (inv *invocation) proxyPool() (string, error) {
	if inv.instance == nil {
		return "", nil
	}
	config, err := models.ParseProviderProxyConfig(inv.instance.Config)
	if err != nil {
		return "", err
	}
	return config.Pool, nil
}

func proxyError(reason, message string) *luaerror.Error {
	return &luaerror.Error{Code: luaerror.CodeUnavailable, Status: 503, Source: luaerror.SourceProxy, Reason: reason, Message: message}
}

// proxiesValue builds ctx.proxies.
func (inv *invocation) proxiesValue() lua.LValue {
	L := inv.sb.L
	pool, err := inv.proxyPool()
	if err != nil {
		L.RaiseError("ctx.proxies: the provider proxy configuration is invalid: %s", err.Error())
	}
	table := L.NewTable()
	if pool != "" {
		table.RawSetString("pool", lua.LString(pool))
	}
	table.RawSetString("pick", L.NewFunction(func(L *lua.LState) int { return inv.luaPick(L, pool) }))
	table.RawSetString("snapshot", L.NewFunction(func(L *lua.LState) int { return inv.luaSnapshot(L, pool) }))
	return luavalue.Freeze(L, table, "ctx.proxies")
}

func (inv *invocation) luaPick(L *lua.LState, pool string) int {
	options := luavalue.CheckOptions(L, L.Get(2), "ctx.proxies:pick", "countries", "limit", "exclude", "timeout", "fallback")
	fallback := options.String("fallback", "fail")
	if fallback != "fail" && fallback != "direct" {
		options.Fail("fallback", "must be \"direct\" or \"fail\"")
	}
	request := models.ProxyRequire{
		Pool:    pool,
		Limit:   options.Integer("limit", 1, 1, maxPickLimit),
		Timeout: options.Duration("timeout", defaultPickTimeout, time.Second, maxPickTimeout),
	}
	for _, country := range options.StringList("countries") {
		country = strings.ToUpper(country)
		if !countryPattern.MatchString(country) {
			options.Fail("countries", "has an invalid country code %q", country)
		}
		request.Countries = append(request.Countries, country)
	}
	for _, id := range options.StringList("exclude") {
		if exit, ok := inv.exits[id]; ok {
			request.Exclude = append(request.Exclude, exit.url)
		}
	}
	empty := func(reason, message string) int {
		if fallback == "direct" {
			L.Push(L.NewTable())
			return 1
		}
		luaerror.Raise(L, proxyError(reason, message))
		return 0
	}
	if pool == "" {
		return empty("no_match", "the provider routes direct")
	}
	if models.IsAutoProxyPool(pool) && !inv.provider.Proxy.AutoPool {
		return empty("auto_pool_rejected", "the provider does not allow the free proxy pool")
	}
	inv.service.wiringMu.RLock()
	proxyService := inv.service.proxyService
	inv.service.wiringMu.RUnlock()
	if proxyService == nil {
		return empty("disabled", "the proxy pool is not available")
	}
	result, err := proxyService.Require(inv.ctx, request)
	if err != nil {
		if inv.ctx.Err() != nil || errors.Is(err, context.Canceled) {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		luaerror.Raise(L, proxyError("no_match", err.Error()))
	}
	if result.Disabled {
		return empty("disabled", "the router proxy switches are off")
	}
	if len(result.Proxies) == 0 {
		if result.TimedOut {
			return empty("timeout", "no proxy exit matched in time")
		}
		return empty("no_match", "no proxy exit matched")
	}
	rows := L.CreateTable(len(result.Proxies), 0)
	for _, view := range result.Proxies {
		rows.Append(inv.exitValue(&proxyExit{url: view.URL, country: view.Country}))
	}
	L.Push(rows)
	return 1
}

func (inv *invocation) luaSnapshot(L *lua.LState, pool string) int {
	options := luavalue.CheckOptions(L, L.Get(2), "ctx.proxies:snapshot", "country", "limit")
	country := strings.ToUpper(options.String("country", ""))
	if country != "" && !countryPattern.MatchString(country) {
		options.Fail("country", "is an invalid country code %q", country)
	}
	limit := options.Integer("limit", 50, 1, 500)
	rows := L.NewTable()
	inv.service.wiringMu.RLock()
	proxyService := inv.service.proxyService
	inv.service.wiringMu.RUnlock()
	if pool == "" || proxyService == nil || (models.IsAutoProxyPool(pool) && !inv.provider.Proxy.AutoPool) {
		L.Push(rows)
		return 1
	}
	views, err := proxyService.Query(pool, country, limit)
	if err != nil {
		luaerror.Raise(L, proxyError("no_match", err.Error()))
	}
	for _, view := range views {
		exit := &proxyExit{url: view.URL, country: view.Country}
		exit.id = exitID(view.URL)
		inv.exits[exit.id] = exit
		row := L.NewTable()
		row.RawSetString("id", lua.LString(exit.id))
		if view.Country != "" {
			row.RawSetString("country", lua.LString(view.Country))
		}
		if view.LatencyMilliseconds > 0 {
			row.RawSetString("latency", lua.LNumber(float64(view.LatencyMilliseconds)/1000))
		}
		rows.Append(row)
	}
	L.Push(rows)
	return 1
}
