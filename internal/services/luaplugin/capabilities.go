package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	lua "github.com/yuin/gopher-lua"
)

const maxParkTTL = 365 * 24 * time.Hour

func parseBoundedDurationSeconds(caller string, L *lua.LState, value lua.LValue, allowZero bool, maxDuration time.Duration) time.Duration {
	number, ok := value.(lua.LNumber)
	if !ok {
		L.RaiseError("%s: ttl must be a number of seconds", caller)
		return 0
	}
	seconds := float64(number)
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		L.RaiseError("%s: ttl must be a finite number of seconds", caller)
		return 0
	}
	if allowZero {
		if seconds < 0 {
			L.RaiseError("%s: ttl must not be negative", caller)
			return 0
		}
	} else if seconds <= 0 {
		L.RaiseError("%s: ttl must be positive", caller)
		return 0
	}
	if seconds > maxDuration.Seconds() {
		L.RaiseError("%s: ttl exceeds maximum of %s", caller, maxDuration)
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}

func (ctx *executionContext) requireCredentialOwned(caller, id string) error {
	if !credentialAllowed(ctx, id) {
		return fmt.Errorf("%s: credential %q is not allowed", caller, id)
	}
	if ctx.providerID == "" || ctx.credentialGet == nil {
		return nil
	}
	credential, err := ctx.credentialGet(ctx.callContext(), id)
	if err != nil {
		return fmt.Errorf("%s: verify credential %q: %w", caller, id, err)
	}
	if credential == nil {
		return fmt.Errorf("%s: credential %q not found", caller, id)
	}
	if credential.ProviderID != "" && credential.ProviderID != ctx.providerID {
		return fmt.Errorf("%s: credential %q belongs to another provider", caller, id)
	}
	return nil
}

// checkAutomation enforces the provider automation switch on shared
// disable/enable writes. Off (or unreadable) denies loudly so plugins fall
// back to private KV parking instead of silently skipping the write.
func (ctx *executionContext) checkAutomation(op string) error {
	if ctx == nil {
		return errors.New("no execution context")
	}
	if ctx.automationOn == nil || !ctx.automationOn(ctx.providerID) {
		return errors.New("automation disabled for provider: enable \"Disable failing credentials\" or park the credential instead")
	}
	return nil
}

// newCredentialsTable builds the llm_router.credentials query interface.
// Installed only when the type key serves credentials. list/get serve
// every context; update serves job contexts only and fails elsewhere.
func newCredentialsTable(L *lua.LState, ctx *executionContext) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("list", L.NewFunction(func(L *lua.LState) int {
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if ctx.credentialList == nil {
			L.RaiseError("llm_router.credentials.list: credential store is not wired")
			return 0
		}
		credentials, listError := ctx.credentialList(ctx.callContext(), ctx.providerID)
		if listError != nil {
			L.RaiseError("llm_router.credentials.list: %s", listError.Error())
			return 0
		}
		usable := make([]*models.Credential, 0, len(credentials))
		disabledCount := 0
		deniedCount := 0
		parkedCount := 0
		for _, credential := range credentials {
			if credential == nil || credential.Disabled {
				disabledCount++
				continue
			}
			if !credentialAllowed(ctx, credential.ID) {
				deniedCount++
				continue
			}
			if ctx.credentialParked != nil {
				if parked, _ := ctx.credentialParked(ctx.callContext(), credential.ID); parked != nil {
					parkedCount++
					continue
				}
			}
			usable = append(usable, credential)
		}
		ordered := prioritizeCredentials(usable, ctx)
		out := L.NewTable()
		for _, credential := range ordered {
			ctx.recordReadCredential(credential.ID)
			out.Append(credentialTable(L, credential))
		}
		ctx.logCredentialsListed(len(credentials), disabledCount, deniedCount, parkedCount, out.Len())
		L.Push(out)
		return 1
	}))
	table.RawSetString("get", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if ctx.credentialGet == nil {
			L.RaiseError("llm_router.credentials.get: credential store is not wired")
			return 0
		}
		credential, getError := ctx.credentialGet(ctx.callContext(), id)
		if getError != nil {
			ctx.logCredentialMissed(id, "error")
			L.Push(lua.LNil)
			return 1
		}
		if credential == nil {
			ctx.logCredentialMissed(id, "missing")
			L.Push(lua.LNil)
			return 1
		}
		if credential.Disabled {
			ctx.logCredentialMissed(id, "disabled")
			L.Push(lua.LNil)
			return 1
		}
		if ctx.providerID != "" && credential.ProviderID != "" && credential.ProviderID != ctx.providerID {
			ctx.logCredentialMissed(id, "wrong_provider")
			L.Push(lua.LNil)
			return 1
		}
		if !credentialAllowed(ctx, credential.ID) {
			ctx.logCredentialMissed(id, "denied")
			L.Push(lua.LNil)
			return 1
		}
		ctx.recordReadCredential(credential.ID)
		L.Push(credentialTable(L, credential))
		return 1
	}))
	table.RawSetString("update", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		dataTable := L.CheckTable(2)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if !ctx.allowCredentialWrite {
			L.RaiseError("llm_router.credentials.update: allowed in job contexts only")
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.update", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialUpdate == nil {
			L.RaiseError("llm_router.credentials.update: credential store is not wired")
			return 0
		}
		data, err := fromLuaValue(dataTable)
		if err != nil {
			L.RaiseError("llm_router.credentials.update: %s", err.Error())
			return 0
		}
		dataMap, ok := data.(map[string]any)
		if !ok {
			L.RaiseError("llm_router.credentials.update: data must be a table")
			return 0
		}
		if uerr := ctx.credentialUpdate(ctx.callContext(), id, dataMap); uerr != nil {
			L.RaiseError("llm_router.credentials.update: %s", uerr.Error())
			return 0
		}
		ctx.logCredentialUpdated(id)
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("disable", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		reason := ""
		if v := L.Get(2); v != lua.LNil {
			s, ok := v.(lua.LString)
			if !ok {
				L.RaiseError("llm_router.credentials.disable: reason must be a string")
				return 0
			}
			reason = string(s)
		}
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if err := ctx.checkAutomation("disable"); err != nil {
			L.RaiseError("llm_router.credentials.disable: %s", err.Error())
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.disable", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialDisable == nil {
			L.RaiseError("llm_router.credentials.disable: credential store is not wired")
			return 0
		}
		if uerr := ctx.credentialDisable(ctx.callContext(), id, reason); uerr != nil {
			L.RaiseError("llm_router.credentials.disable: %s", uerr.Error())
			return 0
		}
		if ctx.stickyCredentialClear != nil {
			ctx.stickyCredentialClear(ctx.providerID, id)
		}
		ctx.logCredentialDisabled(id, reason)
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("enable", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if err := ctx.checkAutomation("enable"); err != nil {
			L.RaiseError("llm_router.credentials.enable: %s", err.Error())
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.enable", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialEnable == nil {
			L.RaiseError("llm_router.credentials.enable: credential store is not wired")
			return 0
		}
		if uerr := ctx.credentialEnable(ctx.callContext(), id); uerr != nil {
			L.RaiseError("llm_router.credentials.enable: %s", uerr.Error())
			return 0
		}
		ctx.logCredentialEnabled(id)
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("park", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		ttl := parseBoundedDurationSeconds("llm_router.credentials.park", L, L.Get(2), false, maxParkTTL)
		reason := ""
		if v := L.Get(3); v != lua.LNil {
			s, ok := v.(lua.LString)
			if !ok {
				L.RaiseError("llm_router.credentials.park: reason must be a string")
				return 0
			}
			reason = string(s)
		}
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.park", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialPark == nil {
			L.RaiseError("llm_router.credentials.park: credential store is not wired")
			return 0
		}
		if uerr := ctx.credentialPark(ctx.callContext(), id, ttl, reason); uerr != nil {
			L.RaiseError("llm_router.credentials.park: %s", uerr.Error())
			return 0
		}
		if ctx.stickyCredentialClear != nil {
			ctx.stickyCredentialClear(ctx.providerID, id)
		}
		ctx.logCredentialParked(id, reason, ttl)
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("unpark", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.unpark", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialUnpark == nil {
			L.RaiseError("llm_router.credentials.unpark: credential store is not wired")
			return 0
		}
		if uerr := ctx.credentialUnpark(ctx.callContext(), id); uerr != nil {
			L.RaiseError("llm_router.credentials.unpark: %s", uerr.Error())
			return 0
		}
		ctx.logCredentialUnparked(id)
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("parked", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.parked", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.credentialParked == nil {
			L.RaiseError("llm_router.credentials.parked: credential store is not wired")
			return 0
		}
		entry, uerr := ctx.credentialParked(ctx.callContext(), id)
		if uerr != nil {
			L.RaiseError("llm_router.credentials.parked: %s", uerr.Error())
			return 0
		}
		if entry == nil {
			L.Push(lua.LNil)
			return 1
		}
		out := L.NewTable()
		out.RawSetString("reason", lua.LString(entry.Reason))
		out.RawSetString("until", lua.LNumber(entry.Until.UTC().Unix()))
		L.Push(out)
		return 1
	}))
	table.RawSetString("stick", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if ctx == nil {
			L.RaiseError("llm_router.credentials: no execution context")
			return 0
		}
		if id == "" {
			L.RaiseError("llm_router.credentials.stick: credential id is required")
			return 0
		}
		if err := ctx.requireCredentialOwned("llm_router.credentials.stick", id); err != nil {
			L.RaiseError("%s", err.Error())
			return 0
		}
		if ctx.stickyCredentialSet != nil {
			ctx.stickyCredentialSet(ctx.providerID, ctx.model.Name(), id)
		}
		if ctx.session != nil {
			ctx.session.SetCredential(ctx.providerID, id)
		}
		L.Push(lua.LTrue)
		return 1
	}))
	return table
}

// prioritizeCredentials promotes the current session's credential first and
// the provider+model sticky credential second, keeping remaining usable
// credentials in deterministic database order.
func prioritizeCredentials(usable []*models.Credential, ctx *executionContext) []*models.Credential {
	if len(usable) <= 1 || ctx == nil {
		return usable
	}
	var priority []string
	if ctx.session != nil {
		if id := ctx.session.Credential(ctx.providerID); id != "" {
			priority = append(priority, id)
		}
	}
	if ctx.stickyCredentialGet != nil {
		if id := ctx.stickyCredentialGet(ctx.providerID, ctx.model.Name()); id != "" {
			duplicate := false
			for _, existing := range priority {
				if existing == id {
					duplicate = true
					break
				}
			}
			if !duplicate {
				priority = append(priority, id)
			}
		}
	}
	if len(priority) == 0 {
		return usable
	}
	ordered := make([]*models.Credential, 0, len(usable))
	promoted := make(map[string]bool, len(priority))
	for _, id := range priority {
		for _, credential := range usable {
			if credential.ID == id {
				ordered = append(ordered, credential)
				promoted[id] = true
				break
			}
		}
	}
	for _, credential := range usable {
		if !promoted[credential.ID] {
			ordered = append(ordered, credential)
		}
	}
	return ordered
}

const (
	defaultProxyRequireTimeout = 60 * time.Second
	maxProxyRequireTimeout     = 15 * time.Minute
	maxProxyRequireLimit       = 50
	maxProxyRequireWant        = 200
	proxyFallbackDirect        = "direct"
	proxyFallbackFail          = "fail"
)

// luaStringList reads an optional array-of-strings option of proxies.require.
func luaStringList(L *lua.LState, optionsTable *lua.LTable, field string) []string {
	v := optionsTable.RawGetString(field)
	if v == lua.LNil {
		return nil
	}
	list, ok := v.(*lua.LTable)
	if !ok {
		L.RaiseError("llm_router.proxies.require: %s must be an array of strings", field)
		return nil
	}
	out := make([]string, 0, list.Len())
	for i := 1; i <= list.Len(); i++ {
		s, ok := list.RawGetInt(i).(lua.LString)
		if !ok {
			L.RaiseError("llm_router.proxies.require: %s[%d] must be a string", field, i)
			return nil
		}
		out = append(out, string(s))
	}
	return out
}

// luaIntOption reads an optional whole-number option within [min, max].
func luaIntOption(L *lua.LState, optionsTable *lua.LTable, field string, min, max int) (int, bool) {
	v := optionsTable.RawGetString(field)
	if v == lua.LNil {
		return 0, false
	}
	n, ok := v.(lua.LNumber)
	if !ok || float64(n) != float64(int(n)) || int(n) < min || int(n) > max {
		L.RaiseError("llm_router.proxies.require: %s must be a whole number between %d and %d", field, min, max)
		return 0, false
	}
	return int(n), true
}

// requireProxies implements llm_router.proxies.require.
func requireProxies(L *lua.LState, ctx *executionContext) int {
	request := models.ProxyRequire{Limit: 1}
	fallback := proxyFallbackFail
	timeout := defaultProxyRequireTimeout
	if arg := L.Get(1); arg != lua.LNil {
		optionsTable, ok := arg.(*lua.LTable)
		if !ok {
			L.RaiseError("llm_router.proxies.require: options must be a table")
			return 0
		}
		if v := optionsTable.RawGetString("pool"); v != lua.LNil {
			s, ok := v.(lua.LString)
			if !ok {
				L.RaiseError("llm_router.proxies.require: pool must be a string")
				return 0
			}
			request.Pool = string(s)
		}
		request.Countries = luaStringList(L, optionsTable, "countries")
		request.Exclude = luaStringList(L, optionsTable, "exclude")
		if n, ok := luaIntOption(L, optionsTable, "limit", 1, maxProxyRequireLimit); ok {
			request.Limit = n
		}
		if n, ok := luaIntOption(L, optionsTable, "want", 1, maxProxyRequireWant); ok {
			request.Want = n
		}
		if n, ok := luaIntOption(L, optionsTable, "timeout_ms", 1, int(maxProxyRequireTimeout/time.Millisecond)); ok {
			timeout = time.Duration(n) * time.Millisecond
		}
		if v := optionsTable.RawGetString("fallback"); v != lua.LNil {
			s, ok := v.(lua.LString)
			if !ok || (string(s) != proxyFallbackDirect && string(s) != proxyFallbackFail) {
				L.RaiseError("llm_router.proxies.require: fallback must be %q or %q", proxyFallbackDirect, proxyFallbackFail)
				return 0
			}
			fallback = string(s)
		}
	}
	if ctx == nil {
		L.RaiseError("llm_router.proxies: no execution context")
		return 0
	}
	if models.IsAutoProxyPool(request.Pool) && !ctx.proxyHints.AutoPoolAllowed() {
		ctx.logProxyRequireEmpty(request, "auto_pool_rejected", false)
		L.Push(lua.LNil)
		L.Push(lua.LString("auto_pool_rejected"))
		return 2
	}
	if ctx.proxyRequire == nil {
		L.RaiseError("llm_router.proxies.require: proxy pool is not wired")
		return 0
	}

	// One wait deadline covers every require call of this execution: the first
	// call fixes it, later calls only consume what is left.
	now := time.Now()
	if ctx.proxyDeadline.IsZero() {
		ctx.proxyDeadline = now.Add(timeout)
	}
	request.Timeout = min(timeout, max(ctx.proxyDeadline.Sub(now), time.Millisecond))

	goCtx := ctx.goCtx
	if goCtx == nil {
		goCtx = context.Background()
	}
	res, err := ctx.proxyRequire(goCtx, request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			ctx.logProxyRequireCanceled(request, err)
			L.Push(lua.LNil)
			L.Push(lua.LString("canceled"))
			return 2
		}
		L.RaiseError("llm_router.proxies.require: %s", err.Error())
		return 0
	}
	if res.Disabled {
		if fallback == proxyFallbackFail {
			ctx.logProxyRequireEmpty(request, "disabled", false)
			L.Push(lua.LNil)
			L.Push(lua.LString("disabled"))
			return 2
		}
		// fallback="direct": the plugin asked to go direct when no proxy is
		// available, which is the case while the router switches are off.
		res.Direct = true
	}
	if len(res.Proxies) == 0 && !res.Direct && fallback == proxyFallbackFail {
		code := "no_match"
		if res.TimedOut {
			code = "timeout"
		}
		ctx.logProxyRequireEmpty(request, code, res.TimedOut)
		L.Push(lua.LNil)
		L.Push(lua.LString(code))
		return 2
	}
	ctx.logProxyRequireSucceeded(request, len(res.Proxies), res.TimedOut, res.Direct)
	proxies := L.NewTable()
	for _, v := range res.Proxies {
		ctx.recordServedProxy(v.URL)
		row := L.NewTable()
		row.RawSetString("id", lua.LString(v.ID))
		row.RawSetString("url", lua.LString(v.URL))
		if v.Country != "" {
			row.RawSetString("country", lua.LString(v.Country))
		}
		row.RawSetString("pool", lua.LString(v.Pool))
		proxies.Append(row)
	}
	out := L.NewTable()
	out.RawSetString("proxies", proxies)
	out.RawSetString("timed_out", lua.LBool(res.TimedOut))
	out.RawSetString("direct", lua.LBool(res.Direct))
	L.Push(out)
	return 1
}

// recordServedProxy remembers a proxy URL handed to the plugin in this
// execution, so a later request through it is admitted without a lookup.
func (ctx *executionContext) recordServedProxy(proxyURL string) {
	if proxyURL == "" {
		return
	}
	ctx.servedProxiesMu.Lock()
	defer ctx.servedProxiesMu.Unlock()
	if ctx.servedProxies == nil {
		ctx.servedProxies = map[string]struct{}{}
	}
	ctx.servedProxies[proxyURL] = struct{}{}
}

// errProxyNotAdmitted rejects a proxy_url the router never issued. Plugins
// may only route through proxies served by proxies.query/require or held in
// the router pools: an arbitrary proxy_url would let a plugin reach any host
// (loopback admin listener, LAN, cloud metadata) around allow_host.
var errProxyNotAdmitted = errors.New("proxy_url is not served by the router proxy pools")

// admitProxy reports whether proxyURL may carry this execution's request.
// Unknown state denies: without the admission hook only URLs served in this
// execution pass.
func (ctx *executionContext) admitProxy(goCtx context.Context, proxyURL string) error {
	ctx.servedProxiesMu.Lock()
	_, served := ctx.servedProxies[proxyURL]
	ctx.servedProxiesMu.Unlock()
	if served {
		return nil
	}
	if ctx.proxyAdmission == nil {
		return errProxyNotAdmitted
	}
	if err := ctx.proxyAdmission(goCtx, proxyURL); err != nil {
		return fmt.Errorf("%w: %v", errProxyNotAdmitted, err)
	}
	return nil
}

// newProxiesTable builds the read-only llm_router.proxies query interface.
// Installed only when the type key serves proxy settings.
func newProxiesTable(L *lua.LState, ctx *executionContext) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("require", L.NewFunction(func(L *lua.LState) int {
		return requireProxies(L, ctx)
	}))
	table.RawSetString("query", L.NewFunction(func(L *lua.LState) int {
		var pool, country string
		limit := 0
		if arg := L.Get(1); arg != lua.LNil {
			optionsTable, ok := arg.(*lua.LTable)
			if !ok {
				L.RaiseError("llm_router.proxies.query: options must be a table")
				return 0
			}
			if v := optionsTable.RawGetString("pool"); v != lua.LNil {
				s, ok := v.(lua.LString)
				if !ok {
					L.RaiseError("llm_router.proxies.query: pool must be a string")
					return 0
				}
				pool = string(s)
			}
			if v := optionsTable.RawGetString("country"); v != lua.LNil {
				s, ok := v.(lua.LString)
				if !ok {
					L.RaiseError("llm_router.proxies.query: country must be a string")
					return 0
				}
				country = string(s)
			}
			if v := optionsTable.RawGetString("limit"); v != lua.LNil {
				n, ok := v.(lua.LNumber)
				if !ok {
					L.RaiseError("llm_router.proxies.query: limit must be a number")
					return 0
				}
				limit = int(n)
			}
		}
		if ctx == nil {
			L.RaiseError("llm_router.proxies: no execution context")
			return 0
		}
		if models.IsAutoProxyPool(pool) && !ctx.proxyHints.AutoPoolAllowed() {
			ctx.logProxyQueried(pool, country, limit, 0)
			L.Push(L.NewTable())
			return 1
		}
		if ctx.proxyQuery == nil {
			L.RaiseError("llm_router.proxies.query: proxy pool is not wired")
			return 0
		}
		views, err := ctx.proxyQuery(pool, country, limit)
		if err != nil {
			L.RaiseError("llm_router.proxies.query: %s", err.Error())
			return 0
		}
		ctx.logProxyQueried(pool, country, limit, len(views))
		out := L.NewTable()
		for _, v := range views {
			ctx.recordServedProxy(v.URL)
			row := L.NewTable()
			row.RawSetString("id", lua.LString(v.ID))
			row.RawSetString("url", lua.LString(v.URL))
			if v.Country != "" {
				row.RawSetString("country", lua.LString(v.Country))
			}
			row.RawSetString("pool", lua.LString(v.Pool))
			out.Append(row)
		}
		L.Push(out)
		return 1
	}))
	return table
}

// credentialAllowed enforces the router-token allow-list: nil means
// unrestricted (admin probes), otherwise only listed IDs serve.
func credentialAllowed(ctx *executionContext, id string) bool {
	if ctx == nil || ctx.allowedCredentials == nil {
		return true
	}
	for _, allowed := range ctx.allowedCredentials {
		if allowed == id {
			return true
		}
	}
	return false
}

func (ctx *executionContext) credentialLogBase() []any {
	if ctx == nil {
		return nil
	}
	return []any{"plugin_id", ctx.pluginID, "type", ctx.typeKey}
}

func (ctx *executionContext) logCredentialsListed(total, disabled, denied, parked, returned int) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(),
		"count", returned,
		"disabled", disabled,
		"denied", denied,
		"parked", parked,
		"total", total,
	)
	ctx.logger.Debug("Credentials listed", arguments...)
}

func (ctx *executionContext) logCredentialMissed(credentialID, reason string) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID, "reason", reason)
	ctx.logger.Debug("Credential lookup missed", arguments...)
}

func (ctx *executionContext) logCredentialUpdated(credentialID string) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID)
	ctx.logger.Info("Credential updated", arguments...)
}

func (ctx *executionContext) logCredentialDisabled(credentialID, reason string) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID)
	if reason != "" {
		arguments = append(arguments, "reason", reason)
	}
	ctx.logger.Info("Credential disabled", arguments...)
}

func (ctx *executionContext) logCredentialEnabled(credentialID string) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID)
	ctx.logger.Info("Credential enabled", arguments...)
}

func (ctx *executionContext) logCredentialParked(credentialID, reason string, ttl time.Duration) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID, "wait", int64(ttl/time.Second))
	if reason != "" {
		arguments = append(arguments, "reason", reason)
	}
	ctx.logger.Debug("Credential parked", arguments...)
}

func (ctx *executionContext) logCredentialUnparked(credentialID string) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(), "cred_id", credentialID)
	ctx.logger.Debug("Credential unparked", arguments...)
}

func (ctx *executionContext) logProxyRequireCanceled(request models.ProxyRequire, requireError error) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(),
		"operation", "require",
		"reason", "canceled",
		"error", requireError.Error(),
		"count", request.Limit,
	)
	ctx.logger.Warn("Proxy request canceled", arguments...)
}

func (ctx *executionContext) logProxyRequireEmpty(request models.ProxyRequire, code string, timedOut bool) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(),
		"operation", "require",
		"code", code,
		"count", 0,
	)
	if timedOut {
		ctx.logger.Warn("Proxy request timed out", arguments...)
		return
	}
	ctx.logger.Debug("Proxy request found no match", arguments...)
}

func (ctx *executionContext) logProxyRequireSucceeded(request models.ProxyRequire, count int, timedOut, direct bool) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(),
		"operation", "require",
		"count", count,
		"direct", direct,
		"timed_out", timedOut,
	)
	_ = request
	ctx.logger.Debug("Proxies required", arguments...)
}

func (ctx *executionContext) logProxyQueried(pool, country string, limit, count int) {
	if ctx == nil || ctx.logger == nil {
		return
	}
	arguments := append(ctx.credentialLogBase(),
		"operation", "query",
		"count", count,
		"limit", limit,
	)
	if pool != "" {
		arguments = append(arguments, "pool", pool)
	}
	if country != "" {
		arguments = append(arguments, "country", country)
	}
	ctx.logger.Debug("Proxies queried", arguments...)
}
