package luaplugin

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// directExit is the exit scope key of the router's own address.
const directExit = "direct"

// observationScope holds the scope keys an observation names.
type observationScope struct {
	model string
	group string
	exit  string
	clear bool
}

// readObservation reads an observation table, or nil to clear a scope.
func (inv *invocation) readObservation(L *lua.LState, value lua.LValue, caller string) (MeterObservation, observationScope) {
	if value == nil || value == lua.LNil {
		return MeterObservation{}, observationScope{clear: true}
	}
	options := luavalue.CheckOptions(L, value, caller, spec.MeterObservation.Names()...)
	observation := MeterObservation{Exhausted: options.Bool("exhausted", false)}
	clear := options.Bool("clear", false)
	number := func(field string) *float64 {
		raw := options.Get(field)
		switch typed := raw.(type) {
		case *lua.LNilType:
			return nil
		case lua.LNumber:
			parsed := float64(typed)
			if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				options.Fail(field, "must be a finite number")
			}
			return &parsed
		case lua.LString:
			parsed, err := strconv.ParseFloat(strings.TrimSpace(string(typed)), 64)
			if err != nil {
				options.Fail(field, "must be a number, got %q", string(typed))
			}
			return &parsed
		}
		options.Fail(field, "must be a number")
		return nil
	}
	observation.Used = number("used")
	observation.Limit = number("limit")
	observation.Remaining = number("remaining")
	observation.Fraction = number("fraction")
	if observation.Fraction != nil && (*observation.Fraction < 0 || *observation.Fraction > 1) {
		options.Fail("fraction", "must be from 0 to 1")
	}
	now := inv.sb.clock.Now()
	if raw := options.Get("resets_at"); raw != lua.LNil {
		seconds := number("resets_at")
		if seconds != nil {
			at := time.Unix(int64(*seconds), 0)
			observation.ResetsAt = &at
		}
	}
	if raw := options.Get("resets_in"); raw != lua.LNil {
		wait, ok := parseResetsIn(raw)
		if !ok {
			options.Fail("resets_in", "must be a duration or a number of seconds, got %q", raw.String())
		}
		at := now.Add(wait)
		observation.ResetsAt = &at
	}
	scope := observationScope{
		model: options.String("model", ""),
		group: options.String("group", ""),
		exit:  options.String("exit", ""),
		clear: clear,
	}
	hasValues := observation.Used != nil || observation.Limit != nil || observation.Remaining != nil || observation.Fraction != nil || observation.Exhausted
	if clear {
		if hasValues || observation.ResetsAt != nil {
			L.RaiseError("%s: clear cannot be combined with reading fields", caller)
		}
		return observation, scope
	}
	if !hasValues {
		L.RaiseError("%s: an observation needs used, limit, remaining, fraction, exhausted or clear", caller)
	}
	return observation, scope
}

// parseResetsIn reads a duration string, a Go duration such as "2m59.5s"
// or a number of seconds.
func parseResetsIn(value lua.LValue) (time.Duration, bool) {
	switch typed := value.(type) {
	case lua.LNumber:
		if typed < 0 {
			return 0, false
		}
		return time.Duration(float64(typed) * float64(time.Second)), true
	case lua.LString:
		text := strings.TrimSpace(string(typed))
		if seconds, err := strconv.ParseFloat(text, 64); err == nil && seconds >= 0 {
			return time.Duration(seconds * float64(time.Second)), true
		}
		if parsed, err := luavalue.ParseDuration(text); err == nil {
			return parsed, true
		}
		if parsed, err := time.ParseDuration(text); err == nil && parsed >= 0 {
			return parsed, true
		}
	}
	return 0, false
}

// meterDeclaration returns the declared meter of the call's provider.
func (inv *invocation) meterDeclaration(L *lua.LState, name, caller string) MeterDescriptor {
	if inv.provider != nil {
		for _, meter := range inv.provider.Meters {
			if meter.Key == name {
				return meter
			}
		}
	}
	L.RaiseError("%s: meter %q is not declared in the provider meters", caller, name)
	return MeterDescriptor{}
}

func (inv *invocation) usageRecorder(L *lua.LState, caller string) UsageRecorder {
	_, _, _, recorder := inv.service.wiring()
	if recorder == nil {
		L.RaiseError("%s: the usage engine is not available", caller)
	}
	return recorder
}

// recordObservation checks the meter scope against what the caller knows
// and stores the reading.
func (inv *invocation) recordObservation(L *lua.LState, caller, meterName string, credentialID, model, exit string, value lua.LValue) {
	meter := inv.meterDeclaration(L, meterName, caller)
	observation, keys := inv.readObservation(L, value, caller)
	if keys.model != "" {
		model = keys.model
	}
	if keys.exit != "" {
		exit = keys.exit
	}
	scope := MeterScope{ProviderID: inv.providerID(), Meter: meterName}
	switch meter.Scope {
	case "provider":
	case "credential":
		scope.CredentialID = credentialID
	case "model":
		scope.Model = model
	case "credential_model":
		scope.CredentialID, scope.Model = credentialID, model
	case "group":
		scope.CredentialID = credentialID
		scope.Group = keys.group
		if scope.Group == "" {
			scope.Group = inv.service.ModelGroup(inv.providerID(), model)
		}
		if scope.Group == "" && len(meter.Groups) == 1 {
			scope.Group = meter.Groups[0]
		}
		if scope.Group == "" {
			L.RaiseError("%s: meter %q has scope group: pass group, or a model whose card sets meter_group", caller, meterName)
		}
		if len(meter.Groups) > 0 && !slices.Contains(meter.Groups, scope.Group) {
			L.RaiseError("%s: meter %q does not cover group %q", caller, meterName, scope.Group)
		}
	case "exit":
		scope.Exit = exit
		if scope.Exit == "" {
			scope.Exit = directExit
		}
	}
	if (meter.Scope == "credential" || meter.Scope == "credential_model" || meter.Scope == "group") && scope.CredentialID == "" {
		L.RaiseError("%s: meter %q has scope %s and needs a credential: use credential:observe or try:observe", caller, meterName, meter.Scope)
	}
	if (meter.Scope == "model" || meter.Scope == "credential_model") && scope.Model == "" {
		L.RaiseError("%s: meter %q has scope %s: pass model", caller, meterName, meter.Scope)
	}
	recorder := inv.usageRecorder(L, caller)
	if keys.clear {
		if err := recorder.Forget(inv.ctx, scope); err != nil {
			if inv.ctx.Err() != nil {
				luaerror.Raise(L, luaerror.Cancelled())
			}
			L.RaiseError("%s: %s", caller, err.Error())
		}
		return
	}
	inv.observed = append(inv.observed, scope)
	if err := recorder.Observe(inv.ctx, scope, observation); err != nil {
		if inv.ctx.Err() != nil {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		L.RaiseError("%s: %s", caller, err.Error())
	}
}

// requestModel returns the bare model of a request call, or "".
func (inv *invocation) requestModel() string {
	if inv.route == nil {
		return ""
	}
	_, model, _ := strings.Cut(inv.route.ModelID, "/")
	return model
}

// usageValue builds ctx.usage.
func (inv *invocation) usageValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	table.RawSetString("observe", L.NewFunction(func(L *lua.LState) int {
		if inv.kind == kindLifecycle {
			L.RaiseError("ctx.usage:observe: lifecycle hooks read usage only")
		}
		inv.recordObservation(L, "ctx.usage:observe", L.CheckString(2), "", inv.requestModel(), "", L.Get(3))
		return 0
	}))
	table.RawSetString("meter", L.NewFunction(func(L *lua.LState) int {
		name := L.CheckString(2)
		meter := inv.meterDeclaration(L, name, "ctx.usage:meter")
		options := luavalue.CheckOptions(L, L.Get(3), "ctx.usage:meter", "credential", "model", "group", "exit")
		scope := MeterScope{ProviderID: inv.providerID(), Meter: name}
		switch meter.Scope {
		case "credential":
			scope.CredentialID = options.String("credential", "")
		case "model":
			scope.Model = options.String("model", "")
		case "credential_model":
			scope.CredentialID, scope.Model = options.String("credential", ""), options.String("model", "")
		case "group":
			scope.CredentialID, scope.Group = options.String("credential", ""), options.String("group", "")
			if scope.Group == "" {
				scope.Group = inv.service.ModelGroup(inv.providerID(), options.String("model", ""))
			}
			if scope.Group == "" && len(meter.Groups) == 1 {
				scope.Group = meter.Groups[0]
			}
		case "exit":
			scope.Exit = options.String("exit", directExit)
		}
		state, err := inv.usageRecorder(L, "ctx.usage:meter").Meter(inv.ctx, scope)
		if err != nil {
			L.RaiseError("ctx.usage:meter: %s", err.Error())
		}
		if state == nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(MeterStateValue(L, state))
		return 1
	}))
	table.RawSetString("convert", L.NewFunction(func(L *lua.LState) int {
		amount := float64(L.CheckNumber(2))
		from := strings.ToUpper(L.CheckString(3))
		to := strings.ToUpper(L.CheckString(4))
		if !currencyPattern.MatchString(from) || !currencyPattern.MatchString(to) {
			L.RaiseError("ctx.usage:convert: currencies are ISO 4217 codes such as USD")
		}
		converted, err := inv.usageRecorder(L, "ctx.usage:convert").Convert(amount, from, to)
		if err != nil {
			L.RaiseError("ctx.usage:convert: %s", err.Error())
		}
		L.Push(lua.LNumber(converted))
		return 1
	}))
	return luavalue.Freeze(L, table, "ctx.usage")
}

// MeterStateValue is a meter state as ctx.usage:meter returns it.
func MeterStateValue(L *lua.LState, state *MeterState) *lua.LTable {
	table := L.NewTable()
	set := func(name string, value *float64) {
		if value != nil {
			table.RawSetString(name, lua.LNumber(*value))
		}
	}
	set("used", state.Used)
	set("limit", state.Limit)
	set("remaining", state.Remaining)
	set("fraction", state.Fraction)
	if state.ResetsAt != nil {
		table.RawSetString("resets_at", lua.LNumber(state.ResetsAt.Unix()))
	}
	table.RawSetString("observed_at", lua.LNumber(state.ObservedAt.Unix()))
	table.RawSetString("exhausted", lua.LBool(state.Exhausted))
	return table
}
