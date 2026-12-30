package luavalue

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// ParseDuration reads "250ms", "30s", "5m", "1h30m", "2m59.56s" or "7d".
func ParseDuration(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, fmt.Errorf("empty duration")
	}
	var total float64
	rest := text
	for rest != "" {
		end := 0
		for end < len(rest) && (rest[end] >= '0' && rest[end] <= '9' || rest[end] == '.') {
			end++
		}
		if end == 0 {
			return 0, fmt.Errorf("invalid duration %q", text)
		}
		amount, err := strconv.ParseFloat(rest[:end], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", text)
		}
		rest = rest[end:]
		unitEnd := 0
		for unitEnd < len(rest) && rest[unitEnd] >= 'a' && rest[unitEnd] <= 'z' {
			unitEnd++
		}
		var unit float64
		switch rest[:unitEnd] {
		case "ms":
			unit = float64(time.Millisecond)
		case "s":
			unit = float64(time.Second)
		case "m":
			unit = float64(time.Minute)
		case "h":
			unit = float64(time.Hour)
		case "d":
			unit = float64(24 * time.Hour)
		default:
			return 0, fmt.Errorf("invalid duration %q: unknown unit %q", text, rest[:unitEnd])
		}
		total += amount * unit
		rest = rest[unitEnd:]
	}
	if total > float64(math.MaxInt64) {
		return 0, fmt.Errorf("duration %q is too long", text)
	}
	return time.Duration(total), nil
}

// DurationValue reads a duration string or a number of seconds.
func DurationValue(value lua.LValue) (time.Duration, error) {
	switch typed := value.(type) {
	case lua.LNumber:
		seconds := float64(typed)
		if seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
			return 0, fmt.Errorf("invalid duration %v", seconds)
		}
		return time.Duration(seconds * float64(time.Second)), nil
	case lua.LString:
		return ParseDuration(string(typed))
	default:
		return 0, fmt.Errorf("expected a duration, got a %s", value.Type().String())
	}
}

// FormatDuration renders a duration as "1h2m3s", "250ms" or "7d".
func FormatDuration(duration time.Duration) string {
	if duration < time.Second {
		return strconv.FormatInt(duration.Milliseconds(), 10) + "ms"
	}
	var builder strings.Builder
	seconds := int64(duration / time.Second)
	if days := seconds / 86400; days > 0 {
		builder.WriteString(strconv.FormatInt(days, 10) + "d")
		seconds %= 86400
	}
	if hours := seconds / 3600; hours > 0 {
		builder.WriteString(strconv.FormatInt(hours, 10) + "h")
		seconds %= 3600
	}
	if minutes := seconds / 60; minutes > 0 {
		builder.WriteString(strconv.FormatInt(minutes, 10) + "m")
		seconds %= 60
	}
	if seconds > 0 || builder.Len() == 0 {
		builder.WriteString(strconv.FormatInt(seconds, 10) + "s")
	}
	return builder.String()
}

// ParseSize reads "64KiB", "512MiB", "2GiB", "10MB" or a plain byte count.
func ParseSize(text string) (int64, error) {
	text = strings.TrimSpace(text)
	end := 0
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || text[end] == '.') {
		end++
	}
	if end == 0 {
		return 0, fmt.Errorf("invalid size %q", text)
	}
	amount, err := strconv.ParseFloat(text[:end], 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q", text)
	}
	units := map[string]float64{
		"": 1, "B": 1,
		"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40,
		"KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
	}
	unit, ok := units[strings.TrimSpace(text[end:])]
	if !ok {
		return 0, fmt.Errorf("invalid size %q: unknown unit %q", text, text[end:])
	}
	total := amount * unit
	if math.IsNaN(total) || math.IsInf(total, 0) || total < 0 || total >= 0x1p63 {
		return 0, fmt.Errorf("invalid size %q: out of range", text)
	}
	return int64(total), nil
}

// SizeValue reads a size string or a number of bytes.
func SizeValue(value lua.LValue) (int64, error) {
	switch typed := value.(type) {
	case lua.LNumber:
		if typed < 0 {
			return 0, fmt.Errorf("invalid size %v", float64(typed))
		}
		return int64(typed), nil
	case lua.LString:
		return ParseSize(string(typed))
	default:
		return 0, fmt.Errorf("expected a size, got a %s", value.Type().String())
	}
}

// Options reads one option table. Unknown keys raise at creation. Every
// accessor raises a crash that names the caller and the field.
type Options struct {
	L      *lua.LState
	Table  *lua.LTable
	caller string
}

// CheckOptions reads the option table at value. Nil means no options.
func CheckOptions(L *lua.LState, value lua.LValue, caller string, allowed ...string) *Options {
	options := &Options{L: L, caller: caller}
	switch typed := value.(type) {
	case *lua.LNilType:
		options.Table = L.NewTable()
		return options
	case *lua.LTable:
		options.Table = typed
	default:
		L.RaiseError("%s: options must be a table, got a %s", caller, value.Type().String())
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		allowedSet[name] = true
	}
	var unknown []string
	options.Table.ForEach(func(key, _ lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok {
			unknown = append(unknown, key.String())
			return
		}
		if !allowedSet[string(name)] {
			unknown = append(unknown, string(name))
		}
	})
	if len(unknown) > 0 {
		sort.Strings(unknown)
		L.RaiseError("%s: unknown option %q", caller, unknown[0])
	}
	return options
}

// Fail raises a crash about field.
func (o *Options) Fail(field, format string, arguments ...any) {
	o.L.RaiseError("%s: %s %s", o.caller, field, fmt.Sprintf(format, arguments...))
}

// Has reports whether field is set.
func (o *Options) Has(field string) bool {
	return o.Table.RawGetString(field) != lua.LNil
}

// Get returns the raw value of field.
func (o *Options) Get(field string) lua.LValue {
	return o.Table.RawGetString(field)
}

// String reads a string field.
func (o *Options) String(field, fallback string) string {
	switch value := o.Get(field).(type) {
	case *lua.LNilType:
		return fallback
	case lua.LString:
		return string(value)
	default:
		o.Fail(field, "must be a string, got a %s", value.Type().String())
		return ""
	}
}

// Bool reads a boolean field.
func (o *Options) Bool(field string, fallback bool) bool {
	switch value := o.Get(field).(type) {
	case *lua.LNilType:
		return fallback
	case lua.LBool:
		return bool(value)
	default:
		o.Fail(field, "must be a boolean, got a %s", value.Type().String())
		return false
	}
}

// Number reads a number field within min and max.
func (o *Options) Number(field string, fallback, min, max float64) float64 {
	switch value := o.Get(field).(type) {
	case *lua.LNilType:
		return fallback
	case lua.LNumber:
		number := float64(value)
		if number < min || number > max || math.IsNaN(number) {
			o.Fail(field, "must be from %v to %v, got %v", min, max, number)
		}
		return number
	default:
		o.Fail(field, "must be a number, got a %s", value.Type().String())
		return 0
	}
}

// Integer reads a whole number field within min and max.
func (o *Options) Integer(field string, fallback, min, max int) int {
	return int(o.Int64(field, int64(fallback), int64(min), int64(max)))
}

// Int64 reads a whole number field within min and max without truncating on 32-bit builds.
func (o *Options) Int64(field string, fallback, min, max int64) int64 {
	number := o.Number(field, float64(fallback), float64(min), float64(max))
	if number != math.Trunc(number) {
		o.Fail(field, "must be a whole number, got %v", number)
	}
	return int64(number)
}

// Duration reads a duration field within min and max.
func (o *Options) Duration(field string, fallback, min, max time.Duration) time.Duration {
	value := o.Get(field)
	if value == lua.LNil {
		return fallback
	}
	duration, err := DurationValue(value)
	if err != nil {
		o.Fail(field, "%s", err.Error())
	}
	if duration < min || duration > max {
		o.Fail(field, "must be from %s to %s, got %s", FormatDuration(min), FormatDuration(max), FormatDuration(duration))
	}
	return duration
}

// Size reads a size field within min and max.
func (o *Options) Size(field string, fallback, min, max int64) int64 {
	value := o.Get(field)
	if value == lua.LNil {
		return fallback
	}
	size, err := SizeValue(value)
	if err != nil {
		o.Fail(field, "%s", err.Error())
	}
	if size < min || size > max {
		o.Fail(field, "must be from %d to %d bytes, got %d", min, max, size)
	}
	return size
}

// Table reads a table field, or nil.
func (o *Options) TableField(field string) *lua.LTable {
	switch value := o.Get(field).(type) {
	case *lua.LNilType:
		return nil
	case *lua.LTable:
		return value
	default:
		o.Fail(field, "must be a table, got a %s", value.Type().String())
		return nil
	}
}

// Function reads a function field, or nil.
func (o *Options) Function(field string) *lua.LFunction {
	switch value := o.Get(field).(type) {
	case *lua.LNilType:
		return nil
	case *lua.LFunction:
		return value
	default:
		o.Fail(field, "must be a function, got a %s", value.Type().String())
		return nil
	}
}

// StringMap reads a table of string to string.
func (o *Options) StringMap(field string) map[string]string {
	table := o.TableField(field)
	if table == nil {
		return nil
	}
	result := map[string]string{}
	table.ForEach(func(key, value lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok {
			o.Fail(field, "keys must be strings")
		}
		switch typed := value.(type) {
		case lua.LString:
			result[string(name)] = string(typed)
		case lua.LNumber:
			result[string(name)] = strconv.FormatFloat(float64(typed), 'f', -1, 64)
		case lua.LBool:
			result[string(name)] = strconv.FormatBool(bool(typed))
		default:
			o.Fail(field, "value of %q must be a string, got a %s", string(name), value.Type().String())
		}
	})
	return result
}

// StringList reads an array of strings.
func (o *Options) StringList(field string) []string {
	table := o.TableField(field)
	if table == nil {
		return nil
	}
	return StringArray(o.L, table, o.caller+": "+field)
}

// StringArray reads an array of strings, raising with label on a bad item.
func StringArray(L *lua.LState, table *lua.LTable, label string) []string {
	count := table.Len()
	result := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		value, ok := table.RawGetInt(i).(lua.LString)
		if !ok {
			L.RaiseError("%s: item %d must be a string", label, i)
		}
		result = append(result, string(value))
	}
	return result
}
