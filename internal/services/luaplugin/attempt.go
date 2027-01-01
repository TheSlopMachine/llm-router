package luaplugin

import (
	"errors"
	"strconv"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// Attempt defaults.
const (
	defaultExitsPerCredential = 3
	maxExitsPerCredential     = 10
	defaultRateLimitWait      = 60 * time.Second
)

// Verdict kinds.
const (
	verdictOK             = "ok"
	verdictNextProxy      = "next_proxy"
	verdictNextCredential = "next_credential"
	verdictCool           = "cool"
	verdictRefresh        = "refresh"
	verdictReject         = "reject"
	verdictUpstreamFault  = "upstream_fault"
	verdictFail           = "fail"
	verdictRetry          = "retry"
)

// namedVerdicts are the verdict names a policy may hold as a string.
var namedVerdicts = map[string]bool{
	verdictOK: true, verdictNextProxy: true, verdictNextCredential: true, verdictRefresh: true,
	verdictReject: true, verdictUpstreamFault: true,
}

// verdict is what a policy decided for one response.
type verdict struct {
	kind string
	// duration of a cool verdict. Zero stands for a growing pause.
	duration time.Duration
	// coolScope overrides the attempt's cooldown: "credential", "model", or "group".
	coolScope string
	coolModel string
	coolGroup string
	reason    string
	err       *luaerror.Error
}

// attemptState is one running ctx:attempt.
type attemptState struct {
	inv        *invocation
	credential *models.Credential
	credValue  lua.LValue
	client     *httpClient
	number     int
	exitURL    string
	retried    bool
	refreshed  bool
}

const verdictMetatableKey = "luaplugin.verdict"

func verdictValue(L *lua.LState, decided *verdict) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = decided
	metatable, ok := L.G.Registry.RawGetString(verdictMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			decided := L.CheckUserData(1).Value.(*verdict)
			if L.CheckString(2) == "kind" {
				L.Push(lua.LString(decided.kind))
				return 1
			}
			L.Push(lua.LNil)
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(verdictMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

// readVerdict reports the verdict a read function returned instead of a
// result.
func readVerdict(results []lua.LValue) (*verdict, bool) {
	if len(results) != 1 {
		return nil, false
	}
	return verdictFrom(results[0])
}

func verdictFrom(value lua.LValue) (*verdict, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	decided, ok := userdata.Value.(*verdict)
	return decided, ok
}

// verdictOptions reads the trailing { reason, error } table of a verdict.
func verdictOptions(L *lua.LState, index int, caller string) (string, *luaerror.Error) {
	value := L.Get(index)
	if text, ok := value.(lua.LString); ok {
		return string(text), nil
	}
	return readVerdictOptions(luavalue.CheckOptions(L, value, caller, "reason", "error"))
}

func readVerdictOptions(options *luavalue.Options) (string, *luaerror.Error) {
	var failure *luaerror.Error
	if options.Has("error") {
		typed, ok := luaerror.From(options.Get("error"))
		if !ok {
			options.Fail("error", "must be an error object from require(\"errors\")")
		}
		failure = typed
	}
	return options.String("reason", ""), failure
}

const tryMetatableKey = "luaplugin.try"

func checkTry(L *lua.LState) *attemptState {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if state, ok := userdata.Value.(*attemptState); ok {
			return state
		}
	}
	L.RaiseError("a try method needs the try object: call it with ':'")
	return nil
}

func (state *attemptState) value(L *lua.LState) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = state
	metatable, ok := L.G.Registry.RawGetString(tryMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := tryMethods(L)
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			state := checkTry(L)
			name := L.CheckString(2)
			switch name {
			case "credential":
				if state.credValue == nil {
					L.Push(lua.LNil)
				} else {
					L.Push(state.credValue)
				}
			case "http":
				L.Push(state.client.value())
			case "number":
				L.Push(lua.LNumber(state.number))
			case "exit":
				if state.exitURL == "" {
					L.Push(lua.LNil)
				} else {
					L.Push(state.inv.exitValue(&proxyExit{url: state.exitURL}))
				}
			case "probe":
				L.Push(lua.LBool(state.inv.probe))
			default:
				L.Push(methods.RawGetString(name))
			}
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(tryMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func tryMethods(L *lua.LState) *lua.LTable {
	methods := L.NewTable()
	simple := func(name, kind string) {
		methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			checkTry(L)
			reason, failure := verdictOptions(L, 2, "try:"+name)
			L.Push(verdictValue(L, &verdict{kind: kind, reason: reason, err: failure}))
			return 1
		}))
	}
	simple("next_proxy", verdictNextProxy)
	simple("next_credential", verdictNextCredential)
	methods.RawSetString("ok", L.NewFunction(func(L *lua.LState) int {
		checkTry(L)
		L.Push(verdictValue(L, &verdict{kind: verdictOK}))
		return 1
	}))
	methods.RawSetString("retry", L.NewFunction(func(L *lua.LState) int {
		checkTry(L)
		L.Push(verdictValue(L, &verdict{kind: verdictRetry}))
		return 1
	}))
	methods.RawSetString("refresh", L.NewFunction(func(L *lua.LState) int {
		checkTry(L)
		L.Push(verdictValue(L, &verdict{kind: verdictRefresh}))
		return 1
	}))
	methods.RawSetString("cool", L.NewFunction(func(L *lua.LState) int {
		checkTry(L)
		duration := coolDuration(L)
		options := luavalue.CheckOptions(L, L.Get(3), "try:cool", "reason", "error", "scope", "model", "group")
		scope := options.String("scope", "")
		model := options.String("model", "")
		group := options.String("group", "")
		if scope != "" && scope != "credential" && scope != "model" && scope != "group" {
			options.Fail("scope", "must be \"credential\", \"model\" or \"group\"")
		}
		if model != "" && group != "" {
			options.Fail("group", "cannot be set together with model")
		}
		if scope != "" && (model != "" || group != "") {
			options.Fail("scope", "cannot be set together with model or group")
		}
		reason, failure := readVerdictOptions(options)
		L.Push(verdictValue(L, &verdict{
			kind: verdictCool, duration: duration,
			coolScope: scope, coolModel: model, coolGroup: group,
			reason: reason, err: failure,
		}))
		return 1
	}))
	methods.RawSetString("reject", L.NewFunction(func(L *lua.LState) int {
		checkTry(L)
		L.Push(verdictValue(L, &verdict{kind: verdictReject, reason: L.OptString(2, "rejected")}))
		return 1
	}))
	errorVerdict := func(name, kind string) {
		methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			checkTry(L)
			typed, ok := luaerror.From(L.Get(2))
			if !ok {
				L.ArgError(2, "must be an error object from require(\"errors\")")
			}
			L.Push(verdictValue(L, &verdict{kind: kind, err: typed}))
			return 1
		}))
	}
	errorVerdict("upstream_fault", verdictUpstreamFault)
	errorVerdict("fail", verdictFail)
	methods.RawSetString("observe", L.NewFunction(func(L *lua.LState) int {
		state := checkTry(L)
		credentialID := ""
		if state.credential != nil {
			credentialID = state.credential.ID
		}
		exit := ""
		if state.exitURL != "" {
			exit = exitID(state.exitURL)
		}
		state.inv.recordObservation(L, "try:observe", L.CheckString(2), credentialID, state.inv.requestModel(), exit, L.Get(3))
		return 0
	}))
	return methods
}

// rateLimitWait reads the wait of a 429 answer: Retry-After, then the
// x-ratelimit-reset-* headers, then 60 seconds.
func rateLimitWait(response *httpResponse, now time.Time) time.Duration {
	if wait, ok := luaerror.ParseRetryAfter(response.HeaderValue("Retry-After"), now); ok {
		return max(wait, time.Second)
	}
	for _, name := range []string{"x-ratelimit-reset-requests", "x-ratelimit-reset-tokens", "x-ratelimit-reset"} {
		if value := response.HeaderValue(name); value != "" {
			if wait, ok := parseResetsIn(lua.LString(value)); ok && wait > 0 {
				return wait
			}
		}
	}
	return defaultRateLimitWait
}

// defaultVerdict is the default policy for a status.
func (state *attemptState) defaultVerdict(response *httpResponse) *verdict {
	inv := state.inv
	now := inv.sb.clock.Now()
	status := response.StatusCode()
	fromResponse := func(code string) *luaerror.Error { return luaerror.FromResponse(response, code, now) }
	switch {
	case status >= 200 && status < 300:
		return &verdict{kind: verdictOK}
	case status == 401:
		return &verdict{kind: verdictRefresh, reason: "rejected key"}
	case status == 402:
		return &verdict{kind: verdictCool, reason: "payment required", err: fromResponse(luaerror.CodePayment)}
	case status == 403:
		return &verdict{kind: verdictNextProxy, err: fromResponse("")}
	case status == 400 || status == 404 || status == 413 || status == 422:
		return &verdict{kind: verdictFail, err: fromResponse("")}
	case status == 429:
		wait := rateLimitWait(response, now)
		return &verdict{kind: verdictCool, duration: wait, reason: "rate limited", err: fromResponse(luaerror.CodeRateLimit).WithRetryAfter(wait)}
	case status == 503:
		return &verdict{kind: verdictFail, err: fromResponse(luaerror.CodeOverloaded)}
	case status == 408 || status >= 500:
		return &verdict{kind: verdictUpstreamFault, err: fromResponse("")}
	}
	return &verdict{kind: verdictFail, err: fromResponse("")}
}

// policyValue finds the most specific policy entry for a status.
func policyValue(policy *lua.LTable, status int) lua.LValue {
	if policy == nil {
		return lua.LNil
	}
	if value := policy.RawGetInt(status); value != lua.LNil {
		return value
	}
	if value := policy.RawGetString(strconv.Itoa(status/100) + "xx"); value != lua.LNil {
		return value
	}
	return policy.RawGetString("default")
}

// decide turns a response, or a transport failure when response is nil,
// into a verdict.
func (state *attemptState) decide(L *lua.LState, policy *lua.LTable, response *httpResponse, responseValue lua.LValue, failure *luaerror.Error) *verdict {
	var entry lua.LValue = lua.LNil
	if response == nil {
		if policy != nil {
			entry = policy.RawGetString("transport")
		}
	} else {
		entry = policyValue(policy, response.StatusCode())
	}
	named := func(name string) *verdict {
		if response == nil {
			return &verdict{kind: name, err: failure}
		}
		base := state.defaultVerdict(response)
		if base.kind == name {
			return base
		}
		return &verdict{kind: name, err: luaerror.FromResponse(response, "", state.inv.sb.clock.Now())}
	}
	switch typed := entry.(type) {
	case *lua.LNilType:
		if response == nil {
			return &verdict{kind: verdictNextProxy, err: failure}
		}
		return state.defaultVerdict(response)
	case lua.LString:
		if !namedVerdicts[string(typed)] {
			L.RaiseError("ctx:attempt: unknown verdict %q in the policy", string(typed))
		}
		return named(string(typed))
	case *lua.LFunction:
		argument := responseValue
		if response == nil {
			argument = luaerror.Value(L, failure)
		}
		L.Push(typed)
		L.Push(argument)
		L.Push(state.value(L))
		state.inv.sb.runtime.RouterCall(L, 2, 1)
		result := L.Get(-1)
		L.Pop(1)
		if name, ok := result.(lua.LString); ok && namedVerdicts[string(name)] {
			return named(string(name))
		}
		decided, ok := verdictFrom(result)
		if !ok {
			L.RaiseError("ctx:attempt: a policy function must return a verdict such as try:ok()")
		}
		if decided.err == nil && response != nil && decided.kind != verdictOK {
			decided.err = luaerror.FromResponse(response, "", state.inv.sb.clock.Now())
		}
		if decided.err == nil && response == nil {
			decided.err = failure
		}
		return decided
	}
	L.RaiseError("ctx:attempt: a policy entry must be a verdict name or a function")
	return nil
}

// protectedCall runs function and returns its results, or the Lua error.
// Memory limits and cancellation pass through: no caller may swallow them.
func (inv *invocation) protectedCall(L *lua.LState, function *lua.LFunction, nret int, arguments ...lua.LValue) ([]lua.LValue, *lua.ApiError) {
	top := L.GetTop()
	L.Push(L.NewFunction(func(L *lua.LState) int {
		base := L.GetTop()
		L.Push(function)
		for _, argument := range arguments {
			L.Push(argument)
		}
		inv.sb.runtime.RouterCall(L, len(arguments), nret)
		return L.GetTop() - base
	}))
	if err := L.PCall(0, nret, nil); err != nil {
		var apiError *lua.ApiError
		if !errors.As(err, &apiError) {
			panic(err)
		}
		if lua.IsMemoryLimitError(err) {
			panic(apiError)
		}
		if typed, ok := luaerror.From(apiError.Object); ok && typed.Code == luaerror.CodeCancelled {
			panic(apiError)
		}
		L.SetTop(top)
		return nil, apiError
	}
	results := make([]lua.LValue, 0, L.GetTop()-top)
	for i := top + 1; i <= L.GetTop(); i++ {
		results = append(results, L.Get(i))
	}
	L.SetTop(top)
	return results, nil
}

// transportFailure returns the typed transport error of a failed call, or
// nil when the failure is something else.
func transportFailure(apiError *lua.ApiError) *luaerror.Error {
	typed, ok := luaerror.From(apiError.Object)
	if !ok || (typed.Source != luaerror.SourceTransport && typed.Source != luaerror.SourceProxy) {
		return nil
	}
	return typed
}

// openAttempt builds require("attempt").
func (sb *sandbox) openAttempt() lua.LValue {
	L := sb.L
	module := L.NewTable()
	defaults := L.NewTable()
	for key, value := range map[string]string{
		"2xx": verdictOK, "403": verdictNextProxy, "408": verdictUpstreamFault, "5xx": verdictUpstreamFault,
		"401": verdictRefresh, "transport": verdictNextProxy,
	} {
		if status, err := strconv.Atoi(key); err == nil {
			defaults.RawSetInt(status, lua.LString(value))
		} else {
			defaults.RawSetString(key, lua.LString(value))
		}
	}
	// Entries whose verdict carries a wait or a chosen error run the
	// router's default for the response.
	builtin := L.NewFunction(func(L *lua.LState) int {
		response := checkResponse(L)
		userdata, ok := L.Get(2).(*lua.LUserData)
		var state *attemptState
		if ok {
			state, ok = userdata.Value.(*attemptState)
		}
		if !ok {
			L.ArgError(2, "expected the try object")
		}
		L.Push(verdictValue(L, state.defaultVerdict(response)))
		return 1
	})
	for _, status := range []int{400, 402, 404, 413, 422, 429, 503} {
		defaults.RawSetInt(status, builtin)
	}
	defaults.RawSetString("default", builtin)
	module.RawSetString("default_policy", luavalue.Freeze(L, defaults, "attempt.default_policy"))
	module.RawSetString("policy", L.NewFunction(func(L *lua.LState) int {
		policy := checkPolicy(L, L.Get(1), "attempt.policy")
		L.Push(luavalue.Freeze(L, policy, "an attempt policy"))
		return 1
	}))
	return module
}

// checkPolicy validates a policy table and copies it.
func checkPolicy(L *lua.LState, value lua.LValue, caller string) *lua.LTable {
	copied := L.NewTable()
	if value == lua.LNil {
		return copied
	}
	if _, ok := value.(*lua.LTable); !ok {
		L.RaiseError("%s: a policy is a table", caller)
	}
	source := luavalue.Unfrozen(L, value).(*lua.LTable)
	source.ForEach(func(key, entry lua.LValue) {
		switch typed := key.(type) {
		case lua.LNumber:
			if typed < 100 || typed > 599 || float64(typed) != float64(int(typed)) {
				L.RaiseError("%s: status keys are 100 to 599, got %s", caller, key.String())
			}
		case lua.LString:
			text := string(typed)
			if text != "transport" && text != "default" && !(len(text) == 3 && strings.HasSuffix(text, "xx") && text[0] >= '1' && text[0] <= '5') {
				L.RaiseError("%s: unknown key %q: use a status, \"4xx\", \"transport\" or \"default\"", caller, text)
			}
		default:
			L.RaiseError("%s: unknown key %s", caller, key.String())
		}
		switch typed := entry.(type) {
		case lua.LString:
			if !namedVerdicts[string(typed)] {
				L.RaiseError("%s: unknown verdict %q", caller, string(typed))
			}
		case *lua.LFunction:
		default:
			L.RaiseError("%s: a policy entry is a verdict name or a function", caller)
		}
		copied.RawSet(key, entry)
	})
	return copied
}

// luaAttempt serves ctx:attempt.
func (inv *invocation) luaAttempt(L *lua.LState) int {
	options := luavalue.CheckOptions(L, L.Get(2), "ctx:attempt", "send", "policy", "read", "cooldown", "credentials", "proxies")
	send := options.Function("send")
	if send == nil {
		options.Fail("send", "is required")
	}
	read := options.Function("read")
	policy := checkPolicy(L, options.Get("policy"), "ctx:attempt: policy")
	exits := options.Integer("proxies", defaultExitsPerCredential, 1, maxExitsPerCredential)
	model := inv.requestModel()
	coolModel, coolGroup := "", ""
	switch typed := options.Get("cooldown").(type) {
	case *lua.LNilType:
	case lua.LString:
		switch typed {
		case "credential":
		case "model":
			coolModel = model
		default:
			options.Fail("cooldown", "must be \"credential\", \"model\" or { group = string }")
		}
	case *lua.LTable:
		groupOptions := luavalue.CheckOptions(L, typed, "ctx:attempt: cooldown", "group")
		coolGroup = groupOptions.String("group", "")
		if coolGroup == "" {
			groupOptions.Fail("group", "is required")
		}
	default:
		options.Fail("cooldown", "must be \"credential\", \"model\" or { group = string }")
	}
	keyless := false
	var credentials []*credentialHandle
	switch typed := options.Get("credentials").(type) {
	case *lua.LNilType:
		if inv.provider == nil || inv.provider.Credentials == nil {
			keyless = true
			break
		}
		usable, err := inv.usableCredentials(usableQuery{model: model, group: coolGroup})
		if err != nil {
			inv.fail(L, "ctx:attempt", err)
		}
		for _, credential := range usable {
			credentials = append(credentials, &credentialHandle{inv: inv, credential: credential})
		}
	case lua.LBool:
		if typed {
			options.Fail("credentials", "must be an array of credentials or false")
		}
		keyless = true
	case *lua.LTable:
		for i := 1; i <= typed.Len(); i++ {
			handle, ok := credentialFrom(typed.RawGetInt(i))
			if !ok {
				options.Fail("credentials", "must hold credential objects")
			}
			credentials = append(credentials, handle)
		}
	default:
		options.Fail("credentials", "must be an array of credentials or false")
	}
	if !keyless && len(credentials) == 0 {
		luaerror.Raise(L, inv.exhaustionError(usableQuery{model: model, group: coolGroup}))
	}
	guard := newSSRFGuard(inv.record.AllowHosts)
	base := inv.defaultClient().(*lua.LUserData).Value.(*httpClient)
	transport := inv.newTransport(guard)
	run := &attemptRun{inv: inv, L: L, send: send, read: read, policy: policy, exits: exits, coolModel: coolModel, coolGroup: coolGroup, model: model, base: base, transport: transport}
	if keyless {
		results, outcome := run.serve(nil)
		if outcome == outcomeDone {
			return results
		}
		if run.lastError != nil {
			luaerror.Raise(L, run.lastError)
		}
		luaerror.Raise(L, luaerror.New(luaerror.CodeUnavailable, "every proxy exit failed"))
	}
	return run.rotate(credentials)
}

// attemptRun is one ctx:attempt call in progress.
type attemptRun struct {
	inv    *invocation
	L      *lua.LState
	send   *lua.LFunction
	read   *lua.LFunction
	policy *lua.LTable
	exits  int
	// coolModel and coolGroup narrow what a cool verdict closes. Without
	// them it closes the whole key.
	coolModel string
	coolGroup string
	model     string
	base      *httpClient
	transport *clientTransport
	number    int
	lastError *luaerror.Error
}

// outcome of serving one credential.
type serveOutcome int

const (
	outcomeNextCredential serveOutcome = iota
	outcomeDone
)

// rotate tries credentials in order, waiting for a free slot when every
// credential is busy.
func (run *attemptRun) rotate(credentials []*credentialHandle) int {
	inv, L := run.inv, run.L
	queue := time.Duration(0)
	if inv.provider != nil && inv.provider.Credentials != nil {
		queue = inv.provider.Credentials.Queue
	}
	deadline := time.Now().Add(queue)
	pending := credentials
	for {
		var busy []*credentialHandle
		changed := inv.service.limiter.waitChange()
		for _, handle := range pending {
			release, ok := inv.acquireCredential(handle.credential)
			if !ok {
				busy = append(busy, handle)
				continue
			}
			results, outcome := run.serveCredential(handle)
			release()
			if outcome == outcomeDone {
				return results
			}
		}
		if len(busy) == 0 {
			break
		}
		if !inv.waitForSlot(changed, deadline) {
			if inv.ctx.Err() != nil {
				luaerror.Raise(L, luaerror.Cancelled())
			}
			if run.lastError != nil {
				luaerror.Raise(L, run.lastError)
			}
			luaerror.Raise(L, busyError())
		}
		pending = busy
	}
	if run.lastError != nil {
		luaerror.Raise(L, run.lastError)
	}
	luaerror.Raise(L, inv.exhaustionError(usableQuery{model: run.model, group: run.coolGroup}))
	return 0
}

func (run *attemptRun) serveCredential(handle *credentialHandle) (int, serveOutcome) {
	inv := run.inv
	credential := handle.credential
	if credential.ExpiresAt != nil && !inv.sb.clock.Now().Before(*credential.ExpiresAt) && inv.functions.refresh != nil {
		refreshed, err := inv.refreshCredential(credential)
		if err != nil {
			var pluginError *PluginError
			if errors.As(err, &pluginError) {
				run.lastError = pluginError.Err
			}
			inv.logAttempt("Credential refresh fails", credential, 0, "", err.Error())
			return 0, outcomeNextCredential
		}
		credential = refreshed
		handle.credential = refreshed
	}
	return run.serve(handle)
}

// serve tries the exits of one credential, or of the keyless call when
// handle is nil.
func (run *attemptRun) serve(handle *credentialHandle) (int, serveOutcome) {
	inv, L := run.inv, run.L
	state := &attemptState{inv: inv}
	if handle != nil {
		state.credential = handle.credential
		state.credValue = inv.credentialValue(handle.credential, "")
	}
	client := run.base.derive()
	client.transport = run.transport
	state.client = client
	inv.attempts = append(inv.attempts, state)
	credentialID := ""
	if state.credential != nil {
		credentialID = state.credential.ID
	}
	for exit := 1; exit <= run.exits; {
		run.number++
		state.number = run.number
		inv.logAttempt("Attempt starts", state.credential, run.number, "", "")
		results, apiError := inv.protectedCall(L, run.send, 1, state.value(L))
		var decided *verdict
		var response *httpResponse
		var responseValue lua.LValue = lua.LNil
		if apiError != nil {
			failure := transportFailure(apiError)
			if failure == nil {
				panic(apiError)
			}
			run.noteExit(state)
			decided = state.decide(L, run.policy, nil, lua.LNil, failure)
		} else {
			responseValue = results[0]
			userdata, ok := responseValue.(*lua.LUserData)
			if ok {
				response, ok = userdata.Value.(*httpResponse)
			}
			if !ok {
				L.RaiseError("ctx:attempt: send must return a response")
			}
			state.exitURL = response.exitURL
			decided = state.decide(L, run.policy, response, responseValue, nil)
		}
		inv.logVerdict(state, decided, response)
		if response != nil && decided.kind != verdictOK {
			response.close()
		}
		if decided.kind == verdictOK {
			if run.read == nil {
				inv.stickAttempt(state)
				L.Push(responseValue)
				return 1, outcomeDone
			}
			readResults, readError := inv.protectedCall(L, run.read, lua.MultRet, responseValue, state.value(L))
			if readError != nil {
				failure := transportFailure(readError)
				if failure == nil || inv.replyStarted() {
					panic(readError)
				}
				run.lastError = failure
				inv.discardReply()
				inv.logAttempt("Attempt read fails", state.credential, run.number, "", failure.Message)
				if !run.rotateExit(state) {
					return 0, outcomeNextCredential
				}
				exit++
				continue
			}
			late, isVerdict := readVerdict(readResults)
			if !isVerdict {
				inv.stickAttempt(state)
				for _, value := range readResults {
					L.Push(value)
				}
				return len(readResults), outcomeDone
			}
			// An accepted response can still carry a failure in its body,
			// such as an error frame in a stream. Before the reply started,
			// read rejects it with a verdict.
			if late.kind == verdictOK || inv.replyStarted() {
				L.RaiseError("ctx:attempt: read may return only a failure verdict, and only before the reply started")
			}
			inv.logVerdict(state, late, response)
			response.close()
			inv.discardReply()
			decided = late
		}
		switch decided.kind {
		case verdictRetry:
			if state.retried {
				run.lastError = decided.err
				return 0, outcomeNextCredential
			}
			state.retried = true
			continue
		case verdictNextProxy:
			run.lastError = decided.err
			if !run.rotateExit(state) {
				return 0, outcomeNextCredential
			}
			exit++
			continue
		case verdictNextCredential:
			run.lastError = decided.err
			return 0, outcomeNextCredential
		case verdictCool:
			run.lastError = decided.err
			if handle != nil && !inv.probe {
				model, group := run.coolModel, run.coolGroup
				switch {
				case decided.coolScope == "credential":
					model, group = "", ""
				case decided.coolScope == "model":
					model, group = inv.requestModel(), ""
				case decided.coolScope == "group":
					model, group = "", inv.service.ModelGroup(inv.providerID(), inv.requestModel())
				case decided.coolModel != "":
					model, group = decided.coolModel, ""
				case decided.coolGroup != "":
					model, group = "", decided.coolGroup
				}
				code := ""
				if decided.err != nil {
					code = decided.err.Code
				}
				if err := inv.block(credentialID, model, group, decided.duration, decided.reason, code); err != nil {
					inv.fail(L, "try:cool", err)
				}
			}
			if handle == nil {
				luaerror.Raise(L, decided.err)
			}
			return 0, outcomeNextCredential
		case verdictRefresh:
			if handle != nil && inv.functions.refresh != nil && !state.refreshed {
				state.refreshed = true
				refreshed, err := inv.refreshCredential(state.credential)
				if err == nil {
					state.credential = refreshed
					handle.credential = refreshed
					state.credValue = inv.credentialValue(refreshed, "")
					continue
				}
			}
			fallthrough
		case verdictReject:
			reason := decided.reason
			if reason == "" {
				reason = "rejected key"
			}
			failure := decided.err
			if failure == nil || failure.Code != luaerror.CodeAuthentication {
				message := reason
				if failure != nil && failure.Message != "" {
					message = failure.Message
				}
				failure = luaerror.New(luaerror.CodeAuthentication, message)
			}
			run.lastError = failure
			if handle == nil {
				luaerror.Raise(L, failure)
			}
			if !inv.probe {
				inv.reject(credentialID, reason)
			}
			inv.suspect(credentialID)
			return 0, outcomeNextCredential
		case verdictUpstreamFault:
			if run.rotateExit(state) && exit < run.exits {
				exit++
				run.lastError = decided.err
				continue
			}
			luaerror.Raise(L, decided.err)
		case verdictFail:
			luaerror.Raise(L, decided.err)
		}
	}
	return 0, outcomeNextCredential
}

// noteExit records the exit of the last request of the attempt transport.
func (run *attemptRun) noteExit(state *attemptState) {
	run.transport.mutex.Lock()
	state.exitURL = run.transport.lastExit
	run.transport.mutex.Unlock()
}

// rotateExit moves the attempt away from its last exit. It reports false
// when the last request went direct and no other exit exists.
func (run *attemptRun) rotateExit(state *attemptState) bool {
	run.transport.mutex.Lock()
	last, router := run.transport.lastExit, run.transport.router
	run.transport.mutex.Unlock()
	if last == "" || router == nil {
		return false
	}
	router.AddAvoid(last, defaultProxyPark)
	return true
}

func (inv *invocation) stickAttempt(state *attemptState) {
	if state.credential == nil || inv.probe || inv.session == nil || inv.instance == nil {
		return
	}
	inv.service.sticky.set(stickyKey(inv.instance.ID, inv.session.ID, inv.requestModel()), state.credential.ID, inv.sb.clock.Now())
}

// suspect queues a background credential test after a failure the key can
// cause.
func (inv *invocation) suspect(credentialID string) {
	if credentialID == "" || inv.probe || inv.kind != kindRequest {
		return
	}
	inv.service.wiringMu.RLock()
	trigger := inv.service.healthTrigger
	inv.service.wiringMu.RUnlock()
	if trigger != nil {
		trigger.SuspectFailed(inv.record.ID, inv.providerKey, credentialID)
	}
}

func (inv *invocation) logAttempt(message string, credential *models.Credential, number int, wait string, detail string) {
	attributes := []any{"plugin", inv.record.ID, "provider_id", inv.providerID(), "type", inv.providerKey}
	if credential != nil {
		attributes = append(attributes, "credential_id", credential.ID)
	}
	if number > 0 {
		attributes = append(attributes, "attempt", number)
	}
	if detail != "" {
		attributes = append(attributes, "detail", inv.redact(detail))
	}
	inv.service.getLogger().Debug(message, attributes...)
}

func (inv *invocation) logVerdict(state *attemptState, decided *verdict, response *httpResponse) {
	attributes := []any{"plugin", inv.record.ID, "provider_id", inv.providerID(), "type", inv.providerKey, "attempt", state.number, "reason", decided.kind}
	if state.credential != nil {
		attributes = append(attributes, "credential_id", state.credential.ID)
	}
	if response != nil {
		attributes = append(attributes, "status", response.StatusCode())
	}
	if decided.duration > 0 {
		attributes = append(attributes, "wait", int64(decided.duration/time.Second))
	}
	if decided.reason != "" {
		attributes = append(attributes, "detail", decided.reason)
	}
	logger := inv.service.getLogger()
	switch decided.kind {
	case verdictOK, verdictRetry:
		logger.Debug("Attempt verdict", attributes...)
	case verdictNextProxy, verdictNextCredential, verdictCool, verdictRefresh:
		logger.Info("Attempt verdict", attributes...)
	case verdictReject:
		logger.Warn("Attempt verdict", attributes...)
	default:
		if decided.err != nil {
			attributes = append(attributes, "code", decided.err.Code)
		}
		if decided.kind == verdictUpstreamFault {
			logger.Error("Attempt verdict", attributes...)
		} else {
			logger.Warn("Attempt verdict", attributes...)
		}
	}
}
