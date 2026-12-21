// Package luavalue converts between Lua values, JSON and Go values, and
// checks the option tables, durations and sizes every module takes.
package luavalue

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// MaxDepth is the deepest nesting JSON encoding and decoding accept.
const MaxDepth = 512

var (
	// ErrDepth marks values nested deeper than MaxDepth.
	ErrDepth = errors.New("nesting deeper than 512 levels")
	// ErrCycle marks tables that contain themselves.
	ErrCycle = errors.New("table contains itself")
)

// Null is the Go value behind json.null. Every state has one userdata
// holding it, and any userdata holding it encodes as null.
type Null struct{}

// Shape is the Go value of the json.array and json.object markers stored
// in a table's metatable.
type Shape string

const (
	ShapeArray  Shape = "array"
	ShapeObject Shape = "object"
)

const shapeField = "__json_shape"

const nullRegistryKey = "luavalue.null"

// NullValue returns the json.null userdata of L.
func NullValue(L *lua.LState) lua.LValue {
	if value, ok := L.G.Registry.RawGetString(nullRegistryKey).(*lua.LUserData); ok {
		return value
	}
	value := L.NewUserData()
	value.Value = Null{}
	metatable := L.NewTable()
	metatable.RawSetString("__tostring", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LString("null"))
		return 1
	}))
	metatable.RawSetString("__metatable", lua.LFalse)
	value.Metatable = metatable
	L.G.Registry.RawSetString(nullRegistryKey, value)
	return value
}

// IsNull reports whether value is json.null.
func IsNull(value lua.LValue) bool {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return false
	}
	_, ok = userdata.Value.(Null)
	return ok
}

// SetShape marks table so it encodes as an array or an object.
func SetShape(L *lua.LState, table *lua.LTable, shape Shape) {
	metatable, ok := table.Metatable.(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		table.Metatable = metatable
	}
	metatable.RawSetString(shapeField, lua.LString(shape))
}

// TableShape returns the forced shape of table, or "".
func TableShape(table *lua.LTable) Shape {
	metatable, ok := table.Metatable.(*lua.LTable)
	if !ok {
		return ""
	}
	if shape, ok := metatable.RawGetString(shapeField).(lua.LString); ok {
		return Shape(shape)
	}
	return ""
}

// EncodeOptions control JSON encoding.
type EncodeOptions struct {
	Pretty   bool
	SortKeys bool
}

type encoder struct {
	buffer  bytes.Buffer
	options EncodeOptions
	visited map[*lua.LTable]bool
	depth   int
}

// Encode writes value as JSON. Object keys keep their insertion order
// unless SortKeys is set.
func Encode(value lua.LValue, options EncodeOptions) ([]byte, error) {
	e := &encoder{options: options, visited: map[*lua.LTable]bool{}}
	if err := e.value(value); err != nil {
		return nil, err
	}
	return e.buffer.Bytes(), nil
}

func (e *encoder) newline() {
	if !e.options.Pretty {
		return
	}
	e.buffer.WriteByte('\n')
	for i := 0; i < e.depth; i++ {
		e.buffer.WriteString("  ")
	}
}

// FormatNumber renders a number for JSON: integers without a fraction,
// others with the shortest exact representation.
func FormatNumber(value float64) (string, error) {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return "", fmt.Errorf("cannot encode %v as JSON", value)
	}
	if value == math.Trunc(value) && math.Abs(value) < 1e15 {
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	}
	return strconv.FormatFloat(value, 'g', -1, 64), nil
}

func (e *encoder) value(value lua.LValue) error {
	switch typed := value.(type) {
	case *lua.LNilType:
		e.buffer.WriteString("null")
	case lua.LBool:
		if typed {
			e.buffer.WriteString("true")
		} else {
			e.buffer.WriteString("false")
		}
	case lua.LNumber:
		text, err := FormatNumber(float64(typed))
		if err != nil {
			return err
		}
		e.buffer.WriteString(text)
	case lua.LString:
		writeString(&e.buffer, string(typed))
	case *lua.LUserData:
		if _, ok := typed.Value.(Null); ok {
			e.buffer.WriteString("null")
			return nil
		}
		if encodable, ok := typed.Value.(interface{ JSONValue() (lua.LValue, bool) }); ok {
			if inner, ok := encodable.JSONValue(); ok {
				return e.value(inner)
			}
		}
		return fmt.Errorf("cannot encode a userdata value")
	case *lua.LTable:
		return e.table(typed)
	default:
		return fmt.Errorf("cannot encode a %s value", value.Type().String())
	}
	return nil
}

// tableKind reports whether table is an array and how long it is.
func tableKind(table *lua.LTable) (isArray bool, length int, err error) {
	shape := TableShape(table)
	length = table.Len()
	hashKeys := 0
	maxIndex := 0
	integerKeys := 0
	table.ForEach(func(key, _ lua.LValue) {
		if number, ok := key.(lua.LNumber); ok && float64(number) == math.Trunc(float64(number)) && number >= 1 {
			integerKeys++
			if int(number) > maxIndex {
				maxIndex = int(number)
			}
			return
		}
		hashKeys++
	})
	switch shape {
	case ShapeArray:
		if hashKeys > 0 {
			return false, 0, fmt.Errorf("a json.array table has non-index keys")
		}
	case ShapeObject:
		return false, 0, nil
	}
	if integerKeys == 0 {
		return shape == ShapeArray, 0, nil
	}
	if hashKeys > 0 {
		return false, 0, fmt.Errorf("a table mixes array items and object keys")
	}
	if maxIndex != integerKeys {
		return false, 0, fmt.Errorf("a sparse array cannot be encoded")
	}
	return true, maxIndex, nil
}

func (e *encoder) table(table *lua.LTable) error {
	if e.visited[table] {
		return ErrCycle
	}
	if e.depth >= MaxDepth {
		return ErrDepth
	}
	e.visited[table] = true
	defer delete(e.visited, table)
	isArray, length, err := tableKind(table)
	if err != nil {
		return err
	}
	e.depth++
	if isArray {
		e.buffer.WriteByte('[')
		for i := 1; i <= length; i++ {
			if i > 1 {
				e.buffer.WriteByte(',')
			}
			e.newline()
			if err := e.value(table.RawGetInt(i)); err != nil {
				return err
			}
		}
		e.depth--
		if length > 0 {
			e.newline()
		}
		e.buffer.WriteByte(']')
		return nil
	}
	keys := make([]string, 0, 8)
	var keyError error
	for key, value := table.Next(lua.LNil); key != lua.LNil; key, value = table.Next(key) {
		_ = value
		switch typed := key.(type) {
		case lua.LString:
			keys = append(keys, string(typed))
		case lua.LNumber:
			keys = append(keys, strconv.FormatFloat(float64(typed), 'g', -1, 64))
		default:
			keyError = fmt.Errorf("an object key must be a string, got a %s", key.Type().String())
		}
	}
	if keyError != nil {
		return keyError
	}
	if e.options.SortKeys {
		sort.Strings(keys)
	}
	e.buffer.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			e.buffer.WriteByte(',')
		}
		e.newline()
		writeString(&e.buffer, key)
		e.buffer.WriteByte(':')
		if e.options.Pretty {
			e.buffer.WriteByte(' ')
		}
		value := table.RawGetString(key)
		if value == lua.LNil {
			if number, err := strconv.ParseFloat(key, 64); err == nil {
				value = table.RawGet(lua.LNumber(number))
			}
		}
		if err := e.value(value); err != nil {
			return err
		}
	}
	e.depth--
	if len(keys) > 0 {
		e.newline()
	}
	e.buffer.WriteByte('}')
	return nil
}

const hexDigits = "0123456789abcdef"

func writeString(buffer *bytes.Buffer, text string) {
	buffer.WriteByte('"')
	start := 0
	for i := 0; i < len(text); {
		c := text[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			buffer.WriteString(text[start:i])
			switch c {
			case '"', '\\':
				buffer.WriteByte('\\')
				buffer.WriteByte(c)
			case '\n':
				buffer.WriteString(`\n`)
			case '\r':
				buffer.WriteString(`\r`)
			case '\t':
				buffer.WriteString(`\t`)
			default:
				buffer.WriteString(`\u00`)
				buffer.WriteByte(hexDigits[c>>4])
				buffer.WriteByte(hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && size == 1 {
			buffer.WriteString(text[start:i])
			buffer.WriteString(`\ufffd`)
			i++
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			buffer.WriteString(text[start:i])
			buffer.WriteString(`\u202`)
			buffer.WriteByte(hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	buffer.WriteString(text[start:])
	buffer.WriteByte('"')
}

// DecodeError is a JSON syntax error with its byte offset.
type DecodeError struct {
	Offset  int
	Message string
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("invalid JSON at byte %d: %s", e.Offset, e.Message)
}

type decoder struct {
	L     *lua.LState
	data  []byte
	at    int
	depth int
	// Null decides what JSON null becomes inside arrays and objects. Nil
	// keys are dropped from objects, and arrays keep their positions with
	// json.null so lengths stay right.
	null lua.LValue
}

// Decode parses JSON into Lua values. Objects keep their key order. null
// becomes nil in objects and at the top level, and json.null inside arrays
// so array positions survive.
func Decode(L *lua.LState, data []byte) (lua.LValue, error) {
	d := &decoder{L: L, data: data, null: NullValue(L)}
	d.space()
	value, err := d.value()
	if err != nil {
		return lua.LNil, err
	}
	d.space()
	if d.at != len(d.data) {
		return lua.LNil, d.fail("unexpected data after the value")
	}
	if IsNull(value) {
		return lua.LNil, nil
	}
	return value, nil
}

func (d *decoder) fail(message string) error {
	return &DecodeError{Offset: d.at, Message: message}
}

func (d *decoder) space() {
	for d.at < len(d.data) {
		switch d.data[d.at] {
		case ' ', '\t', '\n', '\r':
			d.at++
		default:
			return
		}
	}
}

func (d *decoder) literal(text string, value lua.LValue) (lua.LValue, error) {
	if !bytes.HasPrefix(d.data[d.at:], []byte(text)) {
		return lua.LNil, d.fail("invalid literal")
	}
	d.at += len(text)
	return value, nil
}

func (d *decoder) value() (lua.LValue, error) {
	if d.at >= len(d.data) {
		return lua.LNil, d.fail("unexpected end of input")
	}
	switch c := d.data[d.at]; {
	case c == '{':
		return d.object()
	case c == '[':
		return d.array()
	case c == '"':
		text, err := d.string()
		if err != nil {
			return lua.LNil, err
		}
		d.L.AccountBytes(int64(len(text)) + 16)
		return lua.LString(text), nil
	case c == 't':
		return d.literal("true", lua.LTrue)
	case c == 'f':
		return d.literal("false", lua.LFalse)
	case c == 'n':
		return d.literal("null", d.null)
	case c == '-' || c >= '0' && c <= '9':
		return d.number()
	default:
		return lua.LNil, d.fail(fmt.Sprintf("unexpected character %q", c))
	}
}

func (d *decoder) number() (lua.LValue, error) {
	start := d.at
	if d.data[d.at] == '-' {
		d.at++
	}
	digits := func() int {
		begin := d.at
		for d.at < len(d.data) && d.data[d.at] >= '0' && d.data[d.at] <= '9' {
			d.at++
		}
		return d.at - begin
	}
	if d.at < len(d.data) && d.data[d.at] == '0' {
		d.at++
	} else if digits() == 0 {
		return lua.LNil, d.fail("invalid number")
	}
	if d.at < len(d.data) && d.data[d.at] == '.' {
		d.at++
		if digits() == 0 {
			return lua.LNil, d.fail("invalid number")
		}
	}
	if d.at < len(d.data) && (d.data[d.at] == 'e' || d.data[d.at] == 'E') {
		d.at++
		if d.at < len(d.data) && (d.data[d.at] == '+' || d.data[d.at] == '-') {
			d.at++
		}
		if digits() == 0 {
			return lua.LNil, d.fail("invalid number")
		}
	}
	value, err := strconv.ParseFloat(string(d.data[start:d.at]), 64)
	if err != nil {
		var numberError *strconv.NumError
		if !errors.As(err, &numberError) || numberError.Err != strconv.ErrRange {
			return lua.LNil, d.fail("invalid number")
		}
	}
	return lua.LNumber(value), nil
}

func hexValue(c byte) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return rune(c - '0'), true
	case c >= 'a' && c <= 'f':
		return rune(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return rune(c-'A') + 10, true
	}
	return 0, false
}

func (d *decoder) hex4() (rune, error) {
	if d.at+4 > len(d.data) {
		return 0, d.fail("short unicode escape")
	}
	var r rune
	for i := 0; i < 4; i++ {
		v, ok := hexValue(d.data[d.at+i])
		if !ok {
			return 0, d.fail("invalid unicode escape")
		}
		r = r<<4 | v
	}
	d.at += 4
	return r, nil
}

func (d *decoder) string() (string, error) {
	d.at++
	start := d.at
	for d.at < len(d.data) {
		c := d.data[d.at]
		if c == '"' {
			text := string(d.data[start:d.at])
			d.at++
			return text, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", d.fail("control character in string")
		}
		d.at++
	}
	var output []byte
	output = append(output, d.data[start:d.at]...)
	for d.at < len(d.data) {
		c := d.data[d.at]
		switch {
		case c == '"':
			d.at++
			return string(output), nil
		case c < 0x20:
			return "", d.fail("control character in string")
		case c != '\\':
			output = append(output, c)
			d.at++
			continue
		}
		d.at++
		if d.at >= len(d.data) {
			break
		}
		escape := d.data[d.at]
		d.at++
		switch escape {
		case '"', '\\', '/':
			output = append(output, escape)
		case 'b':
			output = append(output, '\b')
		case 'f':
			output = append(output, '\f')
		case 'n':
			output = append(output, '\n')
		case 'r':
			output = append(output, '\r')
		case 't':
			output = append(output, '\t')
		case 'u':
			r, err := d.hex4()
			if err != nil {
				return "", err
			}
			if utf16.IsSurrogate(r) {
				if d.at+6 <= len(d.data) && d.data[d.at] == '\\' && d.data[d.at+1] == 'u' {
					d.at += 2
					low, err := d.hex4()
					if err != nil {
						return "", err
					}
					if combined := utf16.DecodeRune(r, low); combined != utf8.RuneError {
						r = combined
					} else {
						output = utf8.AppendRune(output, utf8.RuneError)
						r = low
					}
				} else {
					r = utf8.RuneError
				}
			}
			output = utf8.AppendRune(output, r)
		default:
			return "", d.fail("invalid escape")
		}
	}
	return "", d.fail("unterminated string")
}

func (d *decoder) enter() error {
	d.depth++
	if d.depth > MaxDepth {
		return d.fail(ErrDepth.Error())
	}
	return nil
}

func (d *decoder) array() (lua.LValue, error) {
	if err := d.enter(); err != nil {
		return lua.LNil, err
	}
	defer func() { d.depth-- }()
	d.at++
	table := d.L.NewTable()
	d.space()
	if d.at < len(d.data) && d.data[d.at] == ']' {
		d.at++
		SetShape(d.L, table, ShapeArray)
		return table, nil
	}
	index := 1
	for {
		d.space()
		value, err := d.value()
		if err != nil {
			return lua.LNil, err
		}
		table.RawSetInt(index, value)
		index++
		d.space()
		if d.at >= len(d.data) {
			return lua.LNil, d.fail("unterminated array")
		}
		if d.data[d.at] == ',' {
			d.at++
			continue
		}
		if d.data[d.at] == ']' {
			d.at++
			return table, nil
		}
		return lua.LNil, d.fail("expected ',' or ']'")
	}
}

func (d *decoder) object() (lua.LValue, error) {
	if err := d.enter(); err != nil {
		return lua.LNil, err
	}
	defer func() { d.depth-- }()
	d.at++
	table := d.L.NewTable()
	d.space()
	if d.at < len(d.data) && d.data[d.at] == '}' {
		d.at++
		return table, nil
	}
	for {
		d.space()
		if d.at >= len(d.data) || d.data[d.at] != '"' {
			return lua.LNil, d.fail("expected a string key")
		}
		key, err := d.string()
		if err != nil {
			return lua.LNil, err
		}
		d.space()
		if d.at >= len(d.data) || d.data[d.at] != ':' {
			return lua.LNil, d.fail("expected ':'")
		}
		d.at++
		d.space()
		value, err := d.value()
		if err != nil {
			return lua.LNil, err
		}
		if !IsNull(value) {
			d.L.AccountBytes(int64(len(key)) + 16)
			table.RawSetString(key, value)
		}
		d.space()
		if d.at >= len(d.data) {
			return lua.LNil, d.fail("unterminated object")
		}
		if d.data[d.at] == ',' {
			d.at++
			continue
		}
		if d.data[d.at] == '}' {
			d.at++
			return table, nil
		}
		return lua.LNil, d.fail("expected ',' or '}'")
	}
}
