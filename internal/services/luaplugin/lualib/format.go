package lualib

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

const formatFlags = "-+ #0"

// formatSpec is one parsed conversion: %[flags][width][.precision]verb.
type formatSpec struct {
	flags        string
	width        int
	precision    int
	hasPrecision bool
	verb         byte
}

func (r *Runtime) parseSpec(L *lua.LState, format string, i int) (formatSpec, int) {
	spec := formatSpec{}
	start := i
	for i < len(format) && strings.IndexByte(formatFlags, format[i]) >= 0 {
		i++
	}
	if i-start > len(formatFlags) {
		L.RaiseError("invalid format (repeated flags)")
	}
	spec.flags = format[start:i]
	digits := 0
	for i < len(format) && isDigit(format[i]) {
		spec.width = spec.width*10 + int(format[i]-'0')
		i++
		digits++
	}
	if digits > 2 {
		L.RaiseError("invalid format (width or precision too long)")
	}
	if i < len(format) && format[i] == '.' {
		i++
		spec.hasPrecision = true
		digits = 0
		for i < len(format) && isDigit(format[i]) {
			spec.precision = spec.precision*10 + int(format[i]-'0')
			i++
			digits++
		}
		if digits > 2 {
			L.RaiseError("invalid format (width or precision too long)")
		}
	}
	if i >= len(format) {
		L.RaiseError("invalid option '%%' to 'format'")
	}
	spec.verb = format[i]
	return spec, i + 1
}

func (spec formatSpec) has(flag byte) bool {
	return strings.IndexByte(spec.flags, flag) >= 0
}

// pad applies width and the '-' and '0' flags to a converted value.
func (spec formatSpec) pad(body string, numeric bool) string {
	if len(body) >= spec.width {
		return body
	}
	fill := spec.width - len(body)
	if spec.has('-') {
		return body + strings.Repeat(" ", fill)
	}
	if numeric && spec.has('0') {
		sign := ""
		if len(body) > 0 && (body[0] == '-' || body[0] == '+' || body[0] == ' ') {
			sign, body = body[:1], body[1:]
		}
		prefix := ""
		if len(body) > 1 && body[0] == '0' && (body[1] == 'x' || body[1] == 'X') {
			prefix, body = body[:2], body[2:]
		}
		return sign + prefix + strings.Repeat("0", fill) + body
	}
	return strings.Repeat(" ", fill) + body
}

func (spec formatSpec) sign(negative bool) string {
	switch {
	case negative:
		return "-"
	case spec.has('+'):
		return "+"
	case spec.has(' '):
		return " "
	}
	return ""
}

func (r *Runtime) integerArgument(L *lua.LState, argument int) int64 {
	value := float64(L.CheckNumber(argument))
	if value != math.Trunc(value) || math.IsInf(value, 0) || math.IsNaN(value) {
		L.ArgError(argument, "number has no integer representation")
	}
	return int64(value)
}

func (spec formatSpec) integer(value int64) string {
	negative := value < 0
	magnitude := uint64(value)
	if negative {
		magnitude = uint64(-value)
	}
	digits := strconv.FormatUint(magnitude, 10)
	if spec.hasPrecision {
		if spec.precision == 0 && magnitude == 0 {
			digits = ""
		}
		for len(digits) < spec.precision {
			digits = "0" + digits
		}
	}
	return spec.sign(negative) + digits
}

// unsigned renders o, u, x and X the way C does for a long: negative values
// show as their 64-bit two's complement.
func (spec formatSpec) unsigned(value int64) string {
	magnitude := uint64(value)
	base := 10
	switch spec.verb {
	case 'o':
		base = 8
	case 'x', 'X':
		base = 16
	}
	digits := strconv.FormatUint(magnitude, base)
	if spec.verb == 'X' {
		digits = strings.ToUpper(digits)
	}
	if spec.hasPrecision {
		if spec.precision == 0 && magnitude == 0 {
			digits = ""
		}
		for len(digits) < spec.precision {
			digits = "0" + digits
		}
	}
	if spec.has('#') && magnitude != 0 {
		switch spec.verb {
		case 'o':
			if !strings.HasPrefix(digits, "0") {
				digits = "0" + digits
			}
		case 'x':
			digits = "0x" + digits
		case 'X':
			digits = "0X" + digits
		}
	}
	return digits
}

func (spec formatSpec) float(value float64) string {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		text := FormatNumber(value)
		if text[0] != '-' {
			text = spec.sign(false) + text
		}
		if spec.verb == 'E' || spec.verb == 'G' {
			text = strings.ToUpper(text)
		}
		return text
	}
	precision := 6
	if spec.hasPrecision {
		precision = spec.precision
	}
	verb := spec.verb
	layout := "%"
	if spec.has('#') {
		layout += "#"
	}
	if spec.has('+') {
		layout += "+"
	} else if spec.has(' ') {
		layout += " "
	}
	if (verb == 'g' || verb == 'G') && precision == 0 {
		precision = 1
	}
	layout += "." + strconv.Itoa(precision) + string(verb)
	return fmt.Sprintf(layout, value)
}

// quote renders %q the way Lua 5.1 does.
func quote(text string) string {
	var output strings.Builder
	output.WriteByte('"')
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch c {
		case '"', '\\', '\n':
			output.WriteByte('\\')
			output.WriteByte(c)
		case '\r':
			output.WriteString("\\r")
		case 0:
			output.WriteString("\\000")
		default:
			output.WriteByte(c)
		}
	}
	output.WriteByte('"')
	return output.String()
}

func (r *Runtime) stringFormat(L *lua.LState) int {
	format := checkString(L, 1)
	argument := 1
	var output strings.Builder
	next := func() int {
		argument++
		if argument > L.GetTop() {
			L.ArgError(argument, "no value")
		}
		return argument
	}
	for i := 0; i < len(format); {
		c := format[i]
		if c != '%' {
			output.WriteByte(c)
			i++
			continue
		}
		i++
		if i < len(format) && format[i] == '%' {
			output.WriteByte('%')
			i++
			continue
		}
		var spec formatSpec
		spec, i = r.parseSpec(L, format, i)
		switch spec.verb {
		case 'c':
			value := r.integerArgument(L, next())
			output.WriteString(spec.pad(string([]byte{byte(value)}), false))
		case 'd', 'i':
			output.WriteString(spec.pad(spec.integer(r.integerArgument(L, next())), !spec.hasPrecision))
		case 'o', 'u', 'x', 'X':
			output.WriteString(spec.pad(spec.unsigned(r.integerArgument(L, next())), !spec.hasPrecision))
		case 'e', 'E', 'f', 'g', 'G':
			value := float64(L.CheckNumber(next()))
			output.WriteString(spec.pad(spec.float(value), !math.IsInf(value, 0) && !math.IsNaN(value)))
		case 'q':
			output.WriteString(quote(checkString(L, next())))
		case 's':
			text := ToString(L, L.CheckAny(next()))
			if spec.hasPrecision && spec.precision < len(text) {
				text = text[:spec.precision]
			}
			output.WriteString(spec.pad(text, false))
		default:
			L.RaiseError("invalid option '%%%c' to 'format'", spec.verb)
		}
		if output.Len() >= 1<<20 {
			L.CheckAllocation(int64(output.Len()))
		}
	}
	L.AccountBytes(int64(output.Len()) + 16)
	L.Push(lua.LString(output.String()))
	return 1
}
