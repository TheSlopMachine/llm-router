package luavalue

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// ToGo converts a JSON-compatible Lua value into Go: nil, bool, float64,
// string, []any and map[string]any. json.null becomes nil.
func ToGo(value lua.LValue) (any, error) {
	return toGo(value, map[*lua.LTable]bool{}, 0)
}

func toGo(value lua.LValue, visited map[*lua.LTable]bool, depth int) (any, error) {
	switch typed := value.(type) {
	case *lua.LNilType:
		return nil, nil
	case lua.LBool:
		return bool(typed), nil
	case lua.LNumber:
		if math.IsInf(float64(typed), 0) || math.IsNaN(float64(typed)) {
			return nil, fmt.Errorf("cannot convert %v", float64(typed))
		}
		return float64(typed), nil
	case lua.LString:
		return string(typed), nil
	case *lua.LUserData:
		if _, ok := typed.Value.(Null); ok {
			return nil, nil
		}
		if encodable, ok := typed.Value.(interface{ JSONValue() (lua.LValue, bool) }); ok {
			if inner, ok := encodable.JSONValue(); ok {
				return toGo(inner, visited, depth)
			}
		}
		return nil, fmt.Errorf("cannot convert a userdata value")
	case *lua.LTable:
		if visited[typed] {
			return nil, ErrCycle
		}
		if depth >= MaxDepth {
			return nil, ErrDepth
		}
		visited[typed] = true
		defer delete(visited, typed)
		isArray, length, err := tableKind(typed)
		if err != nil {
			return nil, err
		}
		if isArray {
			items := make([]any, length)
			for i := 1; i <= length; i++ {
				item, err := toGo(typed.RawGetInt(i), visited, depth+1)
				if err != nil {
					return nil, err
				}
				items[i-1] = item
			}
			return items, nil
		}
		object := map[string]any{}
		var convertError error
		typed.ForEach(func(key, item lua.LValue) {
			if convertError != nil {
				return
			}
			name, ok := key.(lua.LString)
			if !ok {
				convertError = fmt.Errorf("an object key must be a string, got a %s", key.Type().String())
				return
			}
			converted, err := toGo(item, visited, depth+1)
			if err != nil {
				convertError = err
				return
			}
			object[string(name)] = converted
		})
		if convertError != nil {
			return nil, convertError
		}
		return object, nil
	default:
		return nil, fmt.Errorf("cannot convert a %s value", value.Type().String())
	}
}

// ToMap converts a Lua table into map[string]any. Nil gives an empty map.
func ToMap(value lua.LValue) (map[string]any, error) {
	if value == lua.LNil {
		return map[string]any{}, nil
	}
	if _, ok := value.(*lua.LTable); !ok {
		return nil, fmt.Errorf("expected a table, got a %s", value.Type().String())
	}
	converted, err := ToGo(value)
	if err != nil {
		return nil, err
	}
	switch typed := converted.(type) {
	case map[string]any:
		return typed, nil
	case []any:
		if len(typed) == 0 {
			return map[string]any{}, nil
		}
	}
	return nil, fmt.Errorf("expected an object, got an array")
}

// FromGo converts a JSON-compatible Go value into Lua. Map keys are added
// in sorted order, so the result encodes the same way every time. Empty
// slices keep their array shape.
func FromGo(L *lua.LState, value any) lua.LValue {
	switch typed := value.(type) {
	case nil:
		return lua.LNil
	case bool:
		return lua.LBool(typed)
	case string:
		return lua.LString(typed)
	case float64:
		return lua.LNumber(typed)
	case float32:
		return lua.LNumber(typed)
	case int:
		return lua.LNumber(typed)
	case int32:
		return lua.LNumber(typed)
	case int64:
		return lua.LNumber(typed)
	case uint:
		return lua.LNumber(typed)
	case uint64:
		return lua.LNumber(typed)
	case json.Number:
		if number, err := typed.Float64(); err == nil {
			return lua.LNumber(number)
		}
		return lua.LString(typed.String())
	case json.RawMessage:
		decoded, err := Decode(L, typed)
		if err != nil {
			return lua.LNil
		}
		return decoded
	case map[string]any:
		table := L.CreateTable(0, len(typed))
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			table.RawSetString(key, FromGo(L, typed[key]))
		}
		return table
	case map[string]string:
		table := L.CreateTable(0, len(typed))
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			table.RawSetString(key, lua.LString(typed[key]))
		}
		return table
	case []any:
		table := L.CreateTable(len(typed), 0)
		for i, item := range typed {
			converted := FromGo(L, item)
			if converted == lua.LNil {
				converted = NullValue(L)
			}
			table.RawSetInt(i+1, converted)
		}
		if len(typed) == 0 {
			SetShape(L, table, ShapeArray)
		}
		return table
	case []string:
		table := L.CreateTable(len(typed), 0)
		for i, item := range typed {
			table.RawSetInt(i+1, lua.LString(item))
		}
		if len(typed) == 0 {
			SetShape(L, table, ShapeArray)
		}
		return table
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return lua.LNil
		}
		decoded, err := Decode(L, raw)
		if err != nil {
			return lua.LNil
		}
		return decoded
	}
}

// Into decodes a Lua value into a Go struct through JSON.
func Into(value lua.LValue, target any) error {
	raw, err := Encode(value, EncodeOptions{})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}

// FromStruct converts any JSON-marshalable Go value into Lua.
func FromStruct(L *lua.LState, value any) (lua.LValue, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return lua.LNil, err
	}
	return Decode(L, raw)
}
