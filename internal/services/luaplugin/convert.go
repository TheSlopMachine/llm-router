package luaplugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	lua "github.com/yuin/gopher-lua"
)

// Conversion sentinels: Lua values that cannot cross into JSON.
var (
	// ErrUnsupportedLuaType marks functions, userdata and threads.
	ErrUnsupportedLuaType = errors.New("luaplugin: unsupported lua value type")
	// ErrNonStringKey marks tables keyed by non-strings in object position.
	ErrNonStringKey = errors.New("luaplugin: non-string table key")
	// ErrMixedTable marks tables mixing array and object parts.
	ErrMixedTable = errors.New("luaplugin: mixed array/object table")
	// ErrSparseArray marks array tables with holes in 1..n.
	ErrSparseArray = errors.New("luaplugin: sparse array table")
	// ErrTableCycle marks self-referential Lua tables.
	ErrTableCycle = errors.New("luaplugin: cyclic table reference")
	// ErrTableDepth marks Lua tables nested beyond maxLuaTableDepth.
	ErrTableDepth = errors.New("luaplugin: table nesting depth exceeded")
)

const maxLuaTableDepth = 64

// jsonNullValue is the Go value behind the json.null userdata. It encodes
// as JSON null wherever it appears.
type jsonNullValue struct{}

// jsonArrayField marks the metatable json.array sets: the table encodes as
// a JSON array, also when it is empty.
const jsonArrayField = "__json"

func isJSONArray(table *lua.LTable) bool {
	metatable, ok := table.Metatable.(*lua.LTable)
	return ok && metatable.RawGetString(jsonArrayField) == lua.LString("array")
}

// toLuaValue converts JSON-compatible Go values into Lua values.
// Maps become string-keyed tables, slices become 1-based array tables.
func toLuaValue(L *lua.LState, v any) lua.LValue {
	switch typed := v.(type) {
	case nil:
		return lua.LNil
	case bool:
		return lua.LBool(typed)
	case string:
		return lua.LString(typed)
	case float64:
		return lua.LNumber(typed)
	case float32:
		return lua.LNumber(float64(typed))
	case int:
		return lua.LNumber(typed)
	case int64:
		return lua.LNumber(typed)
	case int32:
		return lua.LNumber(typed)
	case json.Number:
		if f, err := typed.Float64(); err == nil {
			return lua.LNumber(f)
		}
		return lua.LString(typed.String())
	case map[string]any:
		table := L.NewTable()
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			table.RawSetString(k, toLuaValue(L, typed[k]))
		}
		return table
	case []any:
		table := L.NewTable()
		for _, item := range typed {
			table.Append(toLuaValue(L, item))
		}
		return table
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return lua.LNil
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return lua.LNil
		}
		return toLuaValue(L, decoded)
	}
}

// fromLuaValue converts a Lua value into JSON-compatible Go values.
// Tables with only consecutive 1-based integer keys become []any, and so do
// tables marked by json.array; all other tables become map[string]any.
// json.null becomes nil. Functions, other userdata and threads, sparse
// arrays, mixed tables and non-string object keys are errors.
func fromLuaValue(v lua.LValue) (any, error) {
	return fromLuaValueVisited(v, nil, 0)
}

func fromLuaValueVisited(v lua.LValue, visited map[*lua.LTable]bool, depth int) (any, error) {
	switch typed := v.(type) {
	case *lua.LNilType:
		return nil, nil
	case *lua.LUserData:
		if _, ok := typed.Value.(jsonNullValue); ok {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedLuaType, v.Type().String())
	case lua.LBool:
		return bool(typed), nil
	case lua.LString:
		return string(typed), nil
	case lua.LNumber:
		return float64(typed), nil
	case *lua.LTable:
		return tableToGoVisited(typed, visited, depth)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedLuaType, v.Type().String())
	}
}

func tableToGo(table *lua.LTable) (any, error) {
	return tableToGoVisited(table, nil, 0)
}

func tableToGoVisited(table *lua.LTable, visited map[*lua.LTable]bool, depth int) (any, error) {
	if table == nil {
		return nil, nil
	}
	if depth >= maxLuaTableDepth {
		return nil, fmt.Errorf("%w: max depth %d", ErrTableDepth, maxLuaTableDepth)
	}
	if visited == nil {
		visited = map[*lua.LTable]bool{}
	}
	if visited[table] {
		return nil, ErrTableCycle
	}
	visited[table] = true
	defer delete(visited, table)
	count := table.Len()
	if count == 0 {
		empty := true
		obj := map[string]any{}
		var convErr error
		table.ForEach(func(k, v lua.LValue) {
			if convErr != nil {
				return
			}
			empty = false
			ks, ok := k.(lua.LString)
			if !ok {
				convErr = fmt.Errorf("%w: %s", ErrNonStringKey, k.Type().String())
				return
			}
			child, err := fromLuaValueVisited(v, visited, depth+1)
			if err != nil {
				convErr = err
				return
			}
			obj[string(ks)] = child
		})
		if convErr != nil {
			return nil, convErr
		}
		if isJSONArray(table) {
			if !empty {
				return nil, fmt.Errorf("%w: json.array table has object keys", ErrMixedTable)
			}
			return []any{}, nil
		}
		if empty {
			return map[string]any{}, nil
		}
		return obj, nil
	}
	// Array-like fast path, but verify every index 1..n exists and
	// reject mixed tables (array part plus string keys).
	array := make([]any, 0, count)
	for i := 1; i <= count; i++ {
		value := table.RawGetInt(i)
		if value == lua.LNil {
			return nil, fmt.Errorf("%w: missing index %d", ErrSparseArray, i)
		}
		child, err := fromLuaValueVisited(value, visited, depth+1)
		if err != nil {
			return nil, err
		}
		array = append(array, child)
	}
	mixed := false
	table.ForEach(func(k, _ lua.LValue) {
		if _, ok := k.(lua.LNumber); !ok {
			mixed = true
		}
	})
	if mixed {
		return nil, fmt.Errorf("%w: %d array items plus object keys", ErrMixedTable, count)
	}
	return array, nil
}

// marshalLua encodes a Lua value to JSON via the Go intermediate form.
// Unconvertible values are errors, never silent empty objects.
func marshalLua(v lua.LValue) ([]byte, error) {
	goVal, err := fromLuaValue(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(goVal)
}

// marshalGoJSON encodes a Go value to JSON.
func marshalGoJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// unmarshalTo unmarshals JSON bytes into target.
func unmarshalTo(raw []byte, target any) error {
	return json.Unmarshal(raw, target)
}

// normalizeEmptyObjects rewrites `"key": {}` to `"key": []` for the given
// keys, at any nesting depth. An empty Lua table encodes as a JSON object,
// but wire fields like choices/tool_calls are arrays — without this,
// emitting an empty choices array (usage-only stream chunks) fails schema
// validation.
func normalizeEmptyObjects(raw []byte, keys ...string) []byte {
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return raw
	}
	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		keySet[k] = true
	}
	if !normalizeValue(generic, keySet) {
		return raw
	}
	out, err := json.Marshal(generic)
	if err != nil {
		return raw
	}
	return out
}

func normalizeValue(v any, keys map[string]bool) bool {
	changed := false
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			if keys[k] {
				if m, isObj := child.(map[string]any); isObj && len(m) == 0 {
					typed[k] = []any{}
					changed = true
					continue
				}
			}
			if normalizeValue(child, keys) {
				changed = true
			}
		}
	case []any:
		for _, child := range typed {
			if normalizeValue(child, keys) {
				changed = true
			}
		}
	}
	return changed
}

// goToLuaJSON marshals a Go value to JSON, decodes it generically and
// pushes the result as a Lua value. The JSON round trip normalizes
// struct tags and omitempty behavior.
func goToLuaJSON(L *lua.LState, v any) lua.LValue {
	raw, err := json.Marshal(v)
	if err != nil {
		return lua.LNil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return lua.LNil
	}
	if decoded == nil {
		return lua.LNil
	}
	return toLuaValue(L, decoded)
}

// luaToGo decodes stack value at idx into target via JSON round trip.
func luaToGo(L *lua.LState, idx int, target any) error {
	v := L.Get(idx)
	raw, err := marshalLua(v)
	if err != nil {
		return fmt.Errorf("encode lua value: %w", err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("decode lua value: %w", err)
	}
	return nil
}

// luaValueToMap decodes a Lua table at idx into map[string]any.
func luaValueToMap(L *lua.LState, idx int) (map[string]any, error) {
	v := L.Get(idx)
	if v == lua.LNil {
		return map[string]any{}, nil
	}
	table, ok := v.(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("expected table, got %s", v.Type().String())
	}
	raw, err := marshalLua(table)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
