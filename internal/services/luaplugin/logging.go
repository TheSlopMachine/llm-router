package luaplugin

import (
	"context"
	"log/slog"
	"sort"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// Log field limits.
const (
	maxLogFields     = pluginspec.LogFields
	maxLogValueBytes = pluginspec.LogValueBytes
	maxLogBodyBytes  = 1000
)

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// identityKeys are the keys the router attaches; plugin fields cannot
// replace them.
var identityKeys = map[string]bool{
	"plugin": true, "provider_id": true, "type": true, "operation": true, "model": true, "token_id": true,
}

func truncateText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// log writes one plugin log line with the router identity attached.
func (sb *sandbox) log(L *lua.LState, severity, message string, fields *lua.LTable) {
	level, ok := logLevels[severity]
	if !ok {
		L.RaiseError("log: unknown severity %q", severity)
	}
	logger := sb.service.getLogger()
	ctx := context.Background()
	if !logger.Enabled(ctx, level) {
		return
	}
	inv := sb.call
	redact := func(text string) string {
		if inv == nil {
			return text
		}
		return inv.redact(text)
	}
	attributes := []any{"plugin", sb.program.pluginID}
	if inv != nil {
		attributes = append(attributes, "operation", string(inv.kind))
		if inv.providerKey != "" {
			attributes = append(attributes, "type", inv.providerKey)
		}
		if id := inv.providerID(); id != "" {
			attributes = append(attributes, "provider_id", id)
		}
		if inv.route != nil {
			attributes = append(attributes, "model", inv.route.ModelID)
			if inv.route.TokenID != "" {
				attributes = append(attributes, "token_id", inv.route.TokenID)
			}
		}
	}
	if fields != nil {
		keys := make([]string, 0)
		fields.ForEach(func(key, _ lua.LValue) {
			if name, ok := key.(lua.LString); ok {
				keys = append(keys, string(name))
			}
		})
		sort.Strings(keys)
		if len(keys) > maxLogFields {
			keys = keys[:maxLogFields]
		}
		for _, key := range keys {
			if identityKeys[key] {
				continue
			}
			value := fields.RawGetString(key)
			var text string
			switch typed := value.(type) {
			case lua.LNumber:
				attributes = append(attributes, key, float64(typed))
				continue
			case lua.LBool:
				attributes = append(attributes, key, bool(typed))
				continue
			case lua.LString:
				text = string(typed)
			case *lua.LTable:
				encoded, err := luavalue.Encode(typed, luavalue.EncodeOptions{})
				if err != nil {
					text = lualib.ToString(L, typed)
				} else {
					text = string(encoded)
				}
			default:
				text = lualib.ToString(L, value)
			}
			limit := maxLogValueBytes
			if key == "body" {
				limit = maxLogBodyBytes
			}
			attributes = append(attributes, key, truncateText(redact(text), limit))
		}
	}
	logger.Log(ctx, level, truncateText(redact(strings.TrimSpace(message)), maxLogValueBytes), attributes...)
}

// logValue builds ctx.log.
func (inv *invocation) logValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	for name := range logLevels {
		severity := name
		table.RawSetString(severity, L.NewFunction(func(L *lua.LState) int {
			message := L.CheckString(2)
			var fields *lua.LTable
			if value := L.Get(3); value != lua.LNil {
				fields = L.CheckTable(3)
			}
			inv.sb.log(L, severity, message, fields)
			return 0
		}))
	}
	return luavalue.Freeze(L, table, "ctx.log")
}
