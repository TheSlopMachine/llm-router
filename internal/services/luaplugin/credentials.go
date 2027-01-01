package luaplugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// Credential limits.
const (
	maxBlockDuration   = pluginspec.CredentialBlock
	stickyTTL          = time.Hour
	busyRetryAfter     = 5 * time.Second
	credentialHookTime = pluginspec.CredentialHookTimeout
)

// Credential states of credentials:all().
const (
	stateActive   = "active"
	stateClosed   = "closed"
	stateDisabled = "disabled"
	stateExpired  = "expired"
)

// stickyCredentials remember the credential of a conversation and model.
type stickyCredentials struct {
	mutex   sync.Mutex
	entries map[string]stickyEntry
}

type stickyEntry struct {
	credentialID string
	until        time.Time
}

func stickyKey(providerID, session, model string) string {
	return providerID + "\x00" + session + "\x00" + model
}

func (sticky *stickyCredentials) get(key string, now time.Time) string {
	sticky.mutex.Lock()
	defer sticky.mutex.Unlock()
	entry, ok := sticky.entries[key]
	if !ok || now.After(entry.until) {
		delete(sticky.entries, key)
		return ""
	}
	return entry.credentialID
}

func (sticky *stickyCredentials) set(key, credentialID string, now time.Time) {
	sticky.mutex.Lock()
	defer sticky.mutex.Unlock()
	if sticky.entries == nil {
		sticky.entries = map[string]stickyEntry{}
	}
	for existing, entry := range sticky.entries {
		if now.After(entry.until) {
			delete(sticky.entries, existing)
		}
	}
	sticky.entries[key] = stickyEntry{credentialID: credentialID, until: now.Add(stickyTTL)}
}

// forget drops every stick of a credential, after a block or a reject.
func (sticky *stickyCredentials) forget(credentialID string) {
	sticky.mutex.Lock()
	defer sticky.mutex.Unlock()
	for key, entry := range sticky.entries {
		if entry.credentialID == credentialID {
			delete(sticky.entries, key)
		}
	}
}

// singleFlight runs one refresh per credential at a time across calls.
type singleFlight struct {
	mutex   sync.Mutex
	flights map[string]*flight
}

type flight struct {
	done chan struct{}
	err  error
}

// begin returns the running flight to wait for, or registers a new one the
// caller owns.
func (group *singleFlight) begin(key string) (*flight, bool) {
	group.mutex.Lock()
	defer group.mutex.Unlock()
	if group.flights == nil {
		group.flights = map[string]*flight{}
	}
	if running, ok := group.flights[key]; ok {
		return running, false
	}
	created := &flight{done: make(chan struct{})}
	group.flights[key] = created
	return created, true
}

func (group *singleFlight) end(key string, owned *flight, err error) {
	group.mutex.Lock()
	delete(group.flights, key)
	group.mutex.Unlock()
	owned.err = err
	close(owned.done)
}

// concurrencyLimiter counts the calls each credential serves.
type concurrencyLimiter struct {
	mutex   sync.Mutex
	busy    map[string]int
	changed chan struct{}
}

func newConcurrencyLimiter() *concurrencyLimiter {
	return &concurrencyLimiter{busy: map[string]int{}, changed: make(chan struct{})}
}

// tryAcquire takes a slot of credentialID when it has one free. limit 0
// means no limit.
func (limiter *concurrencyLimiter) tryAcquire(credentialID string, limit int) bool {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	if limit > 0 && limiter.busy[credentialID] >= limit {
		return false
	}
	limiter.busy[credentialID]++
	return true
}

func (limiter *concurrencyLimiter) release(credentialID string) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	limiter.busy[credentialID]--
	if limiter.busy[credentialID] <= 0 {
		delete(limiter.busy, credentialID)
	}
	close(limiter.changed)
	limiter.changed = make(chan struct{})
}

// waitChange returns a channel closed at the next release.
func (limiter *concurrencyLimiter) waitChange() <-chan struct{} {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	return limiter.changed
}

// credentialHandle is the Go side of a credential object.
type credentialHandle struct {
	inv        *invocation
	credential *models.Credential
	state      string
	data       lua.LValue
}

func (inv *invocation) store(L *lua.LState, caller string) CredentialStore {
	_, store, _, _ := inv.service.wiring()
	if store == nil || inv.instance == nil {
		L.RaiseError("%s: credential storage is not available", caller)
	}
	return store
}

func (inv *invocation) fail(L *lua.LState, caller string, err error) {
	if inv.ctx.Err() != nil {
		luaerror.Raise(L, luaerror.Cancelled())
	}
	L.RaiseError("%s: %s", caller, err.Error())
}

func (inv *invocation) disableFailed() bool {
	if inv.instance == nil {
		return false
	}
	enabled, _ := inv.instance.Config["disable_failed_credentials"].(bool)
	return enabled
}

// credentialAllowed applies the router token allow-list.
func (inv *invocation) credentialAllowed(id string) bool {
	if !inv.restricted {
		return true
	}
	for _, allowed := range inv.allowed {
		if allowed == id {
			return true
		}
	}
	return false
}

// usableQuery selects credentials for a request. Without a group, the card
// of the model names it.
type usableQuery struct {
	model string
	group string
}

// usableCredentials returns the credentials a call may use now, in attempt
// order.
func (inv *invocation) usableCredentials(query usableQuery) ([]*models.Credential, error) {
	_, store, _, usage := inv.service.wiring()
	if store == nil || inv.instance == nil {
		return nil, errors.New("credential storage is not available")
	}
	listed, err := store.List(inv.ctx, inv.instance.ID)
	if err != nil {
		return nil, err
	}
	now := inv.sb.clock.Now()
	refresh := inv.provider.Credentials != nil && inv.provider.Credentials.Refresh
	group := cmp.Or(query.group, inv.service.ModelGroup(inv.instance.ID, query.model))
	var usable []*models.Credential
	for _, credential := range listed {
		if credential.Disabled || !inv.credentialAllowed(credential.ID) {
			continue
		}
		if credential.ExpiresAt != nil && !now.Before(*credential.ExpiresAt) && !refresh {
			continue
		}
		// Manual single-credential probes test whether a cooled model recovered.
		bypassBlocks := inv.probe && inv.restricted && len(inv.allowed) == 1
		if !bypassBlocks && usage != nil && usage.Closed(inv.instance.ID, credential.ID, query.model, group) != nil {
			continue
		}
		if query.model != "" && inv.provider.ModelsPerCredential && !inv.service.credentialListsModel(inv.instance.ID, credential.ID, query.model) {
			continue
		}
		usable = append(usable, credential)
	}
	position := map[string]int{}
	for index, id := range inv.allowed {
		position[id] = index
	}
	sort.SliceStable(usable, func(i, j int) bool {
		left, right := usable[i], usable[j]
		if inv.restricted {
			return position[left.ID] < position[right.ID]
		}
		if (left.Order == 0) != (right.Order == 0) {
			return left.Order != 0
		}
		if left.Order != right.Order {
			return left.Order < right.Order
		}
		return left.CreatedAt.Before(right.CreatedAt)
	})
	if inv.session != nil && query.model != "" {
		if stuck := inv.service.sticky.get(stickyKey(inv.instance.ID, inv.session.ID, query.model), now); stuck != "" {
			for index, credential := range usable {
				if credential.ID == stuck {
					usable = append([]*models.Credential{credential}, append(usable[:index:index], usable[index+1:]...)...)
					break
				}
			}
		}
	}
	return usable, nil
}

func isTemporaryClosureCode(code string) bool {
	return code == "" || code == luaerror.CodeRateLimit || code == luaerror.CodeQuota
}

func closureCodePriority(code string) int {
	switch code {
	case luaerror.CodeModelNotFound:
		return 0
	case luaerror.CodePermission:
		return 1
	case luaerror.CodePayment:
		return 2
	case luaerror.CodeAuthentication:
		return 3
	default:
		return 4
	}
}

// exhaustionError explains why no credential answers a query.
func (inv *invocation) exhaustionError(query usableQuery) *luaerror.Error {
	_, store, _, usage := inv.service.wiring()
	if store == nil || inv.instance == nil {
		return luaerror.New(luaerror.CodeUnavailable, "no usable credential")
	}
	listed, err := store.List(inv.ctx, inv.instance.ID)
	if err != nil {
		return luaerror.New(luaerror.CodeUnavailable, "no usable credential")
	}
	now := inv.sb.clock.Now()
	group := cmp.Or(query.group, inv.service.ModelGroup(inv.instance.ID, query.model))
	var soonestMeter, soonestTemporary, chosenPermanent *Closure
	considered, exhausted := 0, 0
	for _, credential := range listed {
		if credential.Disabled || !inv.credentialAllowed(credential.ID) {
			continue
		}
		if query.model != "" && inv.provider.ModelsPerCredential && !inv.service.credentialListsModel(inv.instance.ID, credential.ID, query.model) {
			continue
		}
		considered++
		if usage == nil {
			break
		}
		closure := usage.Closed(inv.instance.ID, credential.ID, query.model, group)
		if closure == nil {
			return luaerror.New(luaerror.CodeUnavailable, "no usable credential")
		}
		if closure.Meter != "" {
			exhausted++
			if soonestMeter == nil || closure.Until.Before(soonestMeter.Until) {
				soonestMeter = closure
			}
			continue
		}
		if isTemporaryClosureCode(closure.Code) {
			if soonestTemporary == nil || closure.Until.Before(soonestTemporary.Until) {
				soonestTemporary = closure
			}
			continue
		}
		if chosenPermanent == nil ||
			closureCodePriority(closure.Code) < closureCodePriority(chosenPermanent.Code) ||
			(closureCodePriority(closure.Code) == closureCodePriority(chosenPermanent.Code) && closure.Until.Before(chosenPermanent.Until)) {
			chosenPermanent = closure
		}
	}
	if considered == 0 || (soonestMeter == nil && soonestTemporary == nil && chosenPermanent == nil) {
		return luaerror.New(luaerror.CodeUnavailable, "no usable credential")
	}
	if exhausted == considered {
		wait := max(soonestMeter.Until.Sub(now), time.Second)
		return luaerror.New(luaerror.CodeQuota, fmt.Sprintf("every credential is out of %s", soonestMeter.Reason)).WithRetryAfter(wait)
	}
	if soonestTemporary != nil || soonestMeter != nil {
		soonest := soonestTemporary
		if soonest == nil || (soonestMeter != nil && soonestMeter.Until.Before(soonest.Until)) {
			soonest = soonestMeter
		}
		wait := max(soonest.Until.Sub(now), time.Second)
		return luaerror.New(luaerror.CodeRateLimit, "every credential is cooling down").WithRetryAfter(wait)
	}
	message := chosenPermanent.Reason
	if message == "" {
		message = "no usable credential"
	}
	return luaerror.New(chosenPermanent.Code, message)
}

// credentialsValue builds ctx.credentials.
func (inv *invocation) credentialsValue() lua.LValue {
	L := inv.sb.L
	if inv.provider.Credentials == nil {
		return lua.LNil
	}
	table := L.NewTable()
	table.RawSetString("usable", L.NewFunction(func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "ctx.credentials:usable", "model", "group")
		usable, err := inv.usableCredentials(usableQuery{model: options.String("model", ""), group: options.String("group", "")})
		if err != nil {
			inv.fail(L, "ctx.credentials:usable", err)
		}
		result := L.CreateTable(len(usable), 0)
		for _, credential := range usable {
			result.Append(inv.credentialValue(credential, ""))
		}
		L.Push(result)
		return 1
	}))
	table.RawSetString("get", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(2)
		if inv.kind == kindRequest {
			usable, err := inv.usableCredentials(usableQuery{model: inv.requestModel()})
			if err != nil {
				inv.fail(L, "ctx.credentials:get", err)
			}
			for _, credential := range usable {
				if credential.ID == id {
					L.Push(inv.credentialValue(credential, ""))
					return 1
				}
			}
			L.Push(lua.LNil)
			return 1
		}
		credential, err := inv.store(L, "ctx.credentials:get").Get(inv.ctx, id)
		if err != nil || credential == nil || credential.ProviderID != inv.instance.ID {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(inv.credentialValue(credential, ""))
		return 1
	}))
	table.RawSetString("all", L.NewFunction(func(L *lua.LState) int {
		if inv.kind != kindJob && inv.kind != kindView && inv.kind != kindLifecycle {
			L.RaiseError("ctx.credentials:all: only jobs, views and lifecycle hooks list every credential")
		}
		store := inv.store(L, "ctx.credentials:all")
		listed, err := store.List(inv.ctx, inv.instance.ID)
		if err != nil {
			inv.fail(L, "ctx.credentials:all", err)
		}
		now := inv.sb.clock.Now()
		_, _, _, usage := inv.service.wiring()
		result := L.CreateTable(len(listed), 0)
		for _, credential := range listed {
			state := stateActive
			switch {
			case credential.Disabled:
				state = stateDisabled
			case credential.ExpiresAt != nil && !now.Before(*credential.ExpiresAt) && !inv.provider.Credentials.Refresh:
				state = stateExpired
			case usage != nil && usage.Closed(inv.instance.ID, credential.ID, "", "") != nil:
				state = stateClosed
			}
			result.Append(inv.credentialValue(credential, state))
		}
		L.Push(result)
		return 1
	}))
	table.RawSetString("create", L.NewFunction(func(L *lua.LState) int {
		if inv.kind != kindJob && inv.kind != kindView {
			L.RaiseError("ctx.credentials:create: only jobs and views create credentials")
		}
		options := luavalue.CheckOptions(L, L.Get(2), "ctx.credentials:create", "data", "label")
		data, err := luavalue.ToMap(options.Get("data"))
		if err != nil {
			options.Fail("data", "%s", err.Error())
		}
		created, err := inv.createCredential(data, options.String("label", ""), nil)
		if err != nil {
			inv.raiseGo(L, "ctx.credentials:create", err)
		}
		L.Push(inv.credentialValue(created, ""))
		return 1
	}))
	return luavalue.Freeze(L, table, "ctx.credentials")
}

// raiseGo raises a Go error: a typed plugin error as itself, anything else
// as a runtime error with caller.
func (inv *invocation) raiseGo(L *lua.LState, caller string, err error) {
	var pluginError *PluginError
	if errors.As(err, &pluginError) {
		luaerror.Raise(L, pluginError.Err)
	}
	inv.fail(L, caller, err)
}

const credentialMetatableKey = "luaplugin.credential"

func checkCredential(L *lua.LState) *credentialHandle {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if handle, ok := userdata.Value.(*credentialHandle); ok {
			return handle
		}
	}
	L.RaiseError("a credential method needs the credential: call it with ':'")
	return nil
}

// credentialValue builds a credential object. state is set for all().
func (inv *invocation) credentialValue(credential *models.Credential, state string) lua.LValue {
	L := inv.sb.L
	inv.rememberSecrets(credential.Data)
	inv.used[credential.ID] = credential
	handle := &credentialHandle{inv: inv, credential: credential, state: state}
	userdata := L.NewUserData()
	userdata.Value = handle
	metatable, ok := L.G.Registry.RawGetString(credentialMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := credentialMethods(L)
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			handle := checkCredential(L)
			name := L.CheckString(2)
			credential := handle.credential
			switch name {
			case "id":
				L.Push(lua.LString(credential.ID))
			case "label":
				L.Push(lua.LString(credential.Label))
			case "data":
				if handle.data == nil {
					handle.data = luavalue.FromGo(L, credential.Data)
				}
				L.Push(handle.data)
			case "created_at":
				L.Push(lua.LNumber(credential.CreatedAt.Unix()))
			case "expires_at":
				if credential.ExpiresAt == nil {
					L.Push(lua.LNil)
				} else {
					L.Push(lua.LNumber(credential.ExpiresAt.Unix()))
				}
			case "state":
				if handle.state == "" {
					L.Push(lua.LNil)
				} else {
					L.Push(lua.LString(handle.state))
				}
			default:
				L.Push(methods.RawGetString(name))
			}
			return 1
		}))
		metatable.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
			L.RaiseError("a credential is read-only: use credential:update")
			return 0
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(credentialMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func credentialFrom(value lua.LValue) (*credentialHandle, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	handle, ok := userdata.Value.(*credentialHandle)
	return handle, ok
}

func (handle *credentialHandle) requireWrites(L *lua.LState, caller string) {
	if handle.inv.kind == kindLifecycle {
		L.RaiseError("%s: lifecycle hooks never write credentials: use plugin.migrations", caller)
	}
}

func credentialMethods(L *lua.LState) *lua.LTable {
	methods := L.NewTable()
	set := func(name string, function func(handle *credentialHandle, L *lua.LState) int) {
		methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			return function(checkCredential(L), L)
		}))
	}
	set("cool", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:cool")
		duration := coolDuration(L)
		options := luavalue.CheckOptions(L, L.Get(3), "credential:cool", "model", "group", "reason")
		if options.Has("model") && options.Has("group") {
			L.RaiseError("credential:cool: pass model or group, not both")
		}
		if err := handle.inv.block(handle.credential.ID, options.String("model", ""), options.String("group", ""), duration, options.String("reason", ""), ""); err != nil {
			handle.inv.fail(L, "credential:cool", err)
		}
		return 0
	})
	set("reject", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:reject")
		handle.inv.reject(handle.credential.ID, L.OptString(2, "rejected"))
		return 0
	})
	set("restore", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:restore")
		if err := handle.inv.store(L, "credential:restore").EnableByPlugin(handle.inv.ctx, handle.credential.ID); err != nil {
			handle.inv.fail(L, "credential:restore", err)
		}
		return 0
	})
	set("stick", func(handle *credentialHandle, L *lua.LState) int {
		inv := handle.inv
		if inv.session == nil || inv.instance == nil || inv.probe {
			return 0
		}
		model := inv.requestModel()
		inv.service.sticky.set(stickyKey(inv.instance.ID, inv.session.ID, model), handle.credential.ID, inv.sb.clock.Now())
		return 0
	})
	set("update", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:update")
		patch := L.CheckTable(2)
		updated, err := handle.inv.patchCredential(L, handle.credential, patch, nil)
		if err != nil {
			handle.inv.raiseGo(L, "credential:update", err)
		}
		// A person who signs in again may use another account: what was
		// known about the old one no longer holds.
		if handle.inv.kind == kindView {
			if err := handle.inv.usageRecorder(L, "credential:update").ForgetCredentials(handle.inv.ctx, []string{updated.ID}); err != nil {
				handle.inv.fail(L, "credential:update", err)
			}
			handle.inv.notifyCredentialsReset([]string{updated.ID})
		}
		handle.credential = updated
		handle.data = nil
		return 0
	})
	set("refresh", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:refresh")
		refreshed, err := handle.inv.refreshCredential(handle.credential)
		if err != nil {
			handle.inv.raiseGo(L, "credential:refresh", err)
		}
		handle.credential = refreshed
		handle.data = nil
		return 0
	})
	set("status", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:status")
		status := handle.inv.sb.readStatus(L, L.Get(2), "credential:status")
		if err := handle.inv.store(L, "credential:status").SetStatus(handle.inv.ctx, handle.credential.ID, status); err != nil {
			handle.inv.fail(L, "credential:status", err)
		}
		return 0
	})
	set("observe", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:observe")
		handle.inv.recordObservation(L, "credential:observe", L.CheckString(2), handle.credential.ID, handle.inv.requestModel(), "", L.Get(3))
		return 0
	})
	set("billing", func(handle *credentialHandle, L *lua.LState) int {
		handle.requireWrites(L, "credential:billing")
		kind := L.CheckString(2)
		switch kind {
		case BillingMetered, BillingPrepaid, BillingFree, BillingSubscription:
		default:
			L.ArgError(2, "must be metered, prepaid, free or subscription")
		}
		if err := handle.inv.store(L, "credential:billing").SetBilling(handle.inv.ctx, handle.credential.ID, kind); err != nil {
			handle.inv.fail(L, "credential:billing", err)
		}
		handle.inv.billing[handle.credential.ID] = kind
		return 0
	})
	return methods
}

// coolDuration reads the optional duration of a cool call. Zero stands for a
// pause that grows with every refusal in a row.
func coolDuration(L *lua.LState) time.Duration {
	if L.Get(2) == lua.LNil {
		return 0
	}
	duration, err := luavalue.DurationValue(L.Get(2))
	if err != nil || duration <= 0 || duration > maxBlockDuration {
		L.ArgError(2, "duration must be up to 90d, or nil when nobody knows it")
	}
	return duration
}

// block closes a credential, or one model or meter group of it.
func (inv *invocation) block(credentialID, model, group string, duration time.Duration, reason, code string) error {
	_, _, _, usage := inv.service.wiring()
	if usage == nil || inv.instance == nil {
		return errors.New("the usage engine is not available")
	}
	until := usage.Block(BlockScope{ProviderID: inv.instance.ID, CredentialID: credentialID, Model: model, Group: group}, reason, code, duration)
	inv.service.sticky.forget(credentialID)
	attributes := []any{"plugin", inv.record.ID, "provider_id", inv.providerID(), "credential_id", credentialID, "reason", reason, "until", until.UTC().Format(time.RFC3339)}
	if code != "" {
		attributes = append(attributes, "code", code)
	}
	if model != "" {
		attributes = append(attributes, "model", model)
	}
	if group != "" {
		attributes = append(attributes, "scope", group)
	}
	inv.service.getLogger().Info("Credential blocked", attributes...)
	return nil
}

// reject marks a dead key: disable with the switch on, block otherwise. It
// never raises.
func (inv *invocation) reject(credentialID, reason string) {
	_, store, _, _ := inv.service.wiring()
	if store == nil {
		return
	}
	logger := inv.service.getLogger()
	if !inv.disableFailed() {
		if err := inv.block(credentialID, "", "", 0, reason, luaerror.CodeAuthentication); err != nil {
			logger.Error("Credential block fails", "plugin", inv.record.ID, "credential_id", credentialID, "error", err.Error())
			return
		}
		logger.Warn("Credential rejected", "plugin", inv.record.ID, "provider_id", inv.providerID(), "credential_id", credentialID, "reason", reason)
		return
	}
	inv.service.sticky.forget(credentialID)
	if err := store.DisableByPlugin(inv.ctx, credentialID, reason); err != nil {
		logger.Error("Credential disable fails", "plugin", inv.record.ID, "credential_id", credentialID, "error", err.Error())
		return
	}
	logger.Warn("Credential rejected", "plugin", inv.record.ID, "provider_id", inv.providerID(), "credential_id", credentialID, "reason", reason, "detail", "disabled")
}

// validateData runs credentials.validate on data and returns what to store.
func (inv *invocation) validateData(data map[string]any) (map[string]any, error) {
	if inv.functions.validate == nil {
		return data, nil
	}
	results, err := inv.callFunction(inv.functions.validate, 1, inv.ctxValue(), inv.push(data))
	if err != nil {
		return nil, inv.typedError(err)
	}
	if len(results) == 0 || results[0] == lua.LNil {
		return nil, &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, "credentials.validate returns no data")}
	}
	validated, err := luavalue.ToMap(results[0])
	if err != nil {
		return nil, fmt.Errorf("credentials.validate returns invalid data: %w", err)
	}
	return validated, nil
}

// typedError turns a nested call failure into a Go error, keeping typed
// plugin errors typed. Crashes propagate as Lua errors.
func (inv *invocation) typedError(err error) error {
	var apiError *lua.ApiError
	if errors.As(err, &apiError) {
		if lua.IsMemoryLimitError(err) {
			panic(apiError)
		}
		if typed, ok := luaerror.From(apiError.Object); ok {
			if typed.Code == luaerror.CodeCancelled {
				panic(apiError)
			}
			return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: typed}
		}
		panic(apiError)
	}
	return err
}

// suggestLabel runs credentials.label when the label is empty.
func (inv *invocation) suggestLabel(data map[string]any, label string) string {
	if label != "" || inv.functions.label == nil {
		return label
	}
	results, err := inv.callFunction(inv.functions.label, 1, inv.push(data))
	if err != nil || len(results) == 0 {
		return label
	}
	if text, ok := results[0].(lua.LString); ok {
		return string(text)
	}
	return label
}

// createCredential validates and stores a credential, then runs on_create.
// A raising on_create removes the credential again.
func (inv *invocation) createCredential(data map[string]any, label string, expiresAt *time.Time) (*models.Credential, error) {
	_, store, _, _ := inv.service.wiring()
	if store == nil || inv.instance == nil {
		return nil, errors.New("credential storage is not available")
	}
	validated, err := inv.validateData(data)
	if err != nil {
		return nil, err
	}
	label = inv.suggestLabel(validated, label)
	created, err := store.Create(inv.ctx, inv.instance.ID, label, validated, expiresAt)
	if err != nil {
		return nil, err
	}
	if inv.functions.onCreate != nil {
		if err := inv.service.runCredentialHook(inv.ctx, inv.record, inv.instance, HookOnCreate, created, nil); err != nil {
			if removeError := inv.service.deleteCredentialRow(inv.ctx, created.ID); removeError != nil {
				inv.service.getLogger().Error("Credential rollback fails", "plugin", inv.record.ID, "credential_id", created.ID, "error", removeError.Error())
			}
			return nil, err
		}
	}
	inv.notifyCredentialsReset(nil)
	return created, nil
}

func (inv *invocation) notifyCredentialsReset(credentialIDs []string) {
	if inv.instance == nil || inv.provider == nil {
		return
	}
	inv.service.wiringMu.RLock()
	hook := inv.service.credentialsReset
	inv.service.wiringMu.RUnlock()
	if hook != nil {
		hook(inv.ctx, inv.instance.ID, credentialIDs, inv.provider.ModelsPerCredential)
	}
}

// patchCredential merges patch into the data, validates and saves, then
// schedules on_update. expiresAt replaces the expiry when given.
func (inv *invocation) patchCredential(L *lua.LState, credential *models.Credential, patch *lua.LTable, expiresAt *time.Time) (*models.Credential, error) {
	merged := map[string]any{}
	for key, value := range credential.Data {
		merged[key] = value
	}
	var mergeError error
	patch.ForEach(func(key, value lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok {
			mergeError = errors.New("patch keys must be strings")
			return
		}
		if luavalue.IsNull(value) {
			delete(merged, string(name))
			return
		}
		converted, err := luavalue.ToGo(value)
		if err != nil {
			mergeError = fmt.Errorf("patch field %q: %w", string(name), err)
			return
		}
		merged[string(name)] = converted
	})
	if mergeError != nil {
		return nil, mergeError
	}
	return inv.saveCredentialData(credential, merged, expiresAt)
}

func (inv *invocation) saveCredentialData(credential *models.Credential, data map[string]any, expiresAt *time.Time) (*models.Credential, error) {
	_, store, _, _ := inv.service.wiring()
	if store == nil {
		return nil, errors.New("credential storage is not available")
	}
	validated, err := inv.validateData(data)
	if err != nil {
		return nil, err
	}
	if expiresAt == nil {
		expiresAt = credential.ExpiresAt
	}
	if err := store.UpdateData(inv.ctx, credential.ID, validated, expiresAt); err != nil {
		return nil, err
	}
	previous := *credential
	updated := *credential
	updated.Data = validated
	updated.ExpiresAt = expiresAt
	inv.rememberSecrets(validated)
	if inv.functions.onUpdate != nil {
		inv.service.queueCredentialHook(inv.record, inv.instance, HookOnUpdate, &updated, &previous)
	}
	return &updated, nil
}

// refreshCredential runs credentials.refresh once at a time per credential.
// Waiters read the stored result. So does a call that read the credential
// before another one renewed it: upstreams take a refresh token only once.
func (inv *invocation) refreshCredential(credential *models.Credential) (*models.Credential, error) {
	if inv.functions.refresh == nil {
		return nil, errors.New("the provider declares no credentials.refresh")
	}
	_, store, _, _ := inv.service.wiring()
	running, owner := inv.service.refreshes.begin(credential.ID)
	if !owner {
		select {
		case <-running.done:
		case <-inv.ctx.Done():
			return nil, inv.ctx.Err()
		}
		if running.err != nil {
			return nil, running.err
		}
		return store.Get(inv.ctx, credential.ID)
	}
	var refreshed *models.Credential
	var refreshError error
	defer func() { inv.service.refreshes.end(credential.ID, running, refreshError) }()
	refreshed, refreshError = store.Get(inv.ctx, credential.ID)
	if refreshError != nil {
		return nil, refreshError
	}
	var unchanged bool
	unchanged, refreshError = sameCredentialData(credential, refreshed)
	if refreshError != nil || !unchanged {
		return refreshed, refreshError
	}
	refreshed, refreshError = inv.runRefresh(credential)
	return refreshed, refreshError
}

// sameCredentialData compares the data as it is stored: values that come
// from Lua may have other number types.
func sameCredentialData(first, second *models.Credential) (bool, error) {
	firstData, err := json.Marshal(first.Data)
	if err != nil {
		return false, err
	}
	secondData, err := json.Marshal(second.Data)
	if err != nil {
		return false, err
	}
	return bytes.Equal(firstData, secondData), nil
}

func (inv *invocation) runRefresh(credential *models.Credential) (*models.Credential, error) {
	L := inv.sb.L
	results, err := inv.callFunction(inv.functions.refresh, 2, inv.ctxValue(), inv.credentialValue(credential, ""))
	if err != nil {
		typed := inv.typedError(err)
		var pluginError *PluginError
		if errors.As(typed, &pluginError) && pluginError.Err.Code == luaerror.CodeAuthentication {
			inv.reject(credential.ID, "refresh rejected: "+pluginError.Err.Message)
		}
		return nil, typed
	}
	patch, ok := results[0].(*lua.LTable)
	if !ok {
		return nil, errors.New("credentials.refresh must return a data patch table")
	}
	var expiresAt *time.Time
	if seconds, ok := results[1].(lua.LNumber); ok {
		at := time.Unix(int64(seconds), 0)
		expiresAt = &at
	}
	updated, err := inv.patchCredential(L, credential, patch, expiresAt)
	if err != nil {
		return nil, err
	}
	inv.service.getLogger().Info("Credential refreshed", "plugin", inv.record.ID, "provider_id", inv.providerID(), "credential_id", credential.ID)
	return updated, nil
}

// concurrencyLimit returns the concurrency limit of one credential, 0 for
// none.
func (inv *invocation) concurrencyLimit(credential *models.Credential) int {
	descriptor := inv.provider.Credentials
	if descriptor == nil {
		return 0
	}
	if !descriptor.ConcurrencyFunction {
		return descriptor.Concurrency
	}
	results, err := inv.callFunction(inv.functions.concurrency, 1, inv.credentialValue(credential, ""))
	if err != nil {
		panic(err)
	}
	if number, ok := results[0].(lua.LNumber); ok && number >= 1 {
		return int(number)
	}
	return 1
}

// acquireCredential takes a concurrency slot for one credential. The
// release runs when the call ends at the latest.
func (inv *invocation) acquireCredential(credential *models.Credential) (func(), bool) {
	limit := inv.concurrencyLimit(credential)
	if !inv.service.limiter.tryAcquire(credential.ID, limit) {
		return nil, false
	}
	var once sync.Once
	release := func() { once.Do(func() { inv.service.limiter.release(credential.ID) }) }
	inv.onClose(release)
	return release, true
}

// waitForSlot waits up to the provider queue for any credential to free.
// changed comes from waitChange before the caller tried the credentials, so
// a slot that frees in between is not missed.
func (inv *invocation) waitForSlot(changed <-chan struct{}, deadline time.Time) bool {
	wait := time.Until(deadline)
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-changed:
		return true
	case <-timer.C:
		return false
	case <-inv.ctx.Done():
		return false
	}
}

// busyError is raised when every credential stays busy past the queue.
func busyError() *luaerror.Error {
	return luaerror.New(luaerror.CodeRateLimit, "every credential is busy").WithRetryAfter(busyRetryAfter)
}

// deleteCredentialRow removes a credential the runtime created.
func (s *Service) deleteCredentialRow(ctx context.Context, id string) error {
	s.wiringMu.RLock()
	remover := s.removeCredential
	s.wiringMu.RUnlock()
	if remover == nil {
		return errors.New("credential removal is not available")
	}
	return remover(ctx, id)
}
