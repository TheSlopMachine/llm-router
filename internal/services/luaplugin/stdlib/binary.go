package stdlib

import (
	"encoding/binary"
	"math"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// binaryItem is one item of a Lua 5.3 string.pack format.
type binaryItem struct {
	kind   byte
	size   int
	signed bool
}

func parseBinaryFormat(L *lua.LState, format string) ([]binaryItem, []bool) {
	var items []binaryItem
	var orders []bool
	little := true
	readSize := func(i *int, fallback int) int {
		start := *i
		for *i < len(format) && format[*i] >= '0' && format[*i] <= '9' {
			*i++
		}
		if start == *i {
			return fallback
		}
		size := 0
		for _, c := range format[start:*i] {
			size = size*10 + int(c-'0')
		}
		return size
	}
	for i := 0; i < len(format); {
		c := format[i]
		i++
		switch c {
		case ' ':
			continue
		case '<', '=':
			little = true
			continue
		case '>':
			little = false
			continue
		case 'b', 'B':
			items = append(items, binaryItem{kind: 'i', size: 1, signed: c == 'b'})
		case 'h', 'H':
			items = append(items, binaryItem{kind: 'i', size: 2, signed: c == 'h'})
		case 'i', 'I':
			size := readSize(&i, 4)
			if size < 1 || size > 8 {
				L.RaiseError("encoding.binary: integral size %d out of limits [1,8]", size)
			}
			items = append(items, binaryItem{kind: 'i', size: size, signed: c == 'i'})
		case 'l', 'L', 'j', 'J':
			items = append(items, binaryItem{kind: 'i', size: 8, signed: c == 'l' || c == 'j'})
		case 'f':
			items = append(items, binaryItem{kind: 'f', size: 4})
		case 'd', 'n':
			items = append(items, binaryItem{kind: 'f', size: 8})
		case 's':
			size := readSize(&i, 8)
			if size < 1 || size > 8 {
				L.RaiseError("encoding.binary: length size %d out of limits [1,8]", size)
			}
			items = append(items, binaryItem{kind: 's', size: size})
		case 'z':
			items = append(items, binaryItem{kind: 'z'})
		case 'x':
			items = append(items, binaryItem{kind: 'x', size: 1})
		default:
			L.RaiseError("encoding.binary: invalid format option '%c'", c)
		}
		orders = append(orders, little)
	}
	return items, orders
}

func putInteger(output []byte, value uint64, size int, little bool) {
	for i := 0; i < size; i++ {
		shift := uint(8 * i)
		if little {
			output[i] = byte(value >> shift)
		} else {
			output[size-1-i] = byte(value >> shift)
		}
	}
}

func getInteger(input []byte, size int, little, signed bool) float64 {
	var value uint64
	for i := 0; i < size; i++ {
		var b byte
		if little {
			b = input[i]
		} else {
			b = input[size-1-i]
		}
		value |= uint64(b) << uint(8*i)
	}
	if signed && size < 8 && value&(1<<uint(8*size-1)) != 0 {
		value |= ^uint64(0) << uint(8*size)
	}
	if signed {
		return float64(int64(value))
	}
	return float64(value)
}

func openBinary(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "pack", func(L *lua.LState) int {
		items, orders := parseBinaryFormat(L, L.CheckString(1))
		var output strings.Builder
		argument := 2
		for index, item := range items {
			little := orders[index]
			switch item.kind {
			case 'i':
				number := float64(L.CheckNumber(argument))
				argument++
				buffer := make([]byte, item.size)
				putInteger(buffer, uint64(int64(number)), item.size, little)
				output.Write(buffer)
			case 'f':
				number := float64(L.CheckNumber(argument))
				argument++
				buffer := make([]byte, item.size)
				order := binary.ByteOrder(binary.LittleEndian)
				if !little {
					order = binary.BigEndian
				}
				if item.size == 4 {
					order.PutUint32(buffer, math.Float32bits(float32(number)))
				} else {
					order.PutUint64(buffer, math.Float64bits(number))
				}
				output.Write(buffer)
			case 's':
				text := L.CheckString(argument)
				argument++
				if item.size < 8 && uint64(len(text)) >= 1<<uint(8*item.size) {
					L.ArgError(argument-1, "string length does not fit in given size")
				}
				buffer := make([]byte, item.size)
				putInteger(buffer, uint64(len(text)), item.size, little)
				output.Write(buffer)
				output.WriteString(text)
			case 'z':
				text := L.CheckString(argument)
				argument++
				if strings.IndexByte(text, 0) >= 0 {
					L.ArgError(argument-1, "string contains zeros")
				}
				output.WriteString(text)
				output.WriteByte(0)
			case 'x':
				output.WriteByte(0)
			}
		}
		pushString(L, output.String())
		return 1
	})
	function(L, module, "unpack", func(L *lua.LState) int {
		items, orders := parseBinaryFormat(L, L.CheckString(1))
		data := L.CheckString(2)
		position := L.OptInt(3, 1) - 1
		if position < 0 || position > len(data) {
			L.ArgError(3, "initial position out of string")
		}
		need := func(size int) {
			if position+size > len(data) {
				L.ArgError(2, "data string too short")
			}
		}
		count := 0
		for index, item := range items {
			little := orders[index]
			switch item.kind {
			case 'i':
				need(item.size)
				L.Push(lua.LNumber(getInteger([]byte(data[position:position+item.size]), item.size, little, item.signed)))
				position += item.size
				count++
			case 'f':
				need(item.size)
				order := binary.ByteOrder(binary.LittleEndian)
				if !little {
					order = binary.BigEndian
				}
				chunk := []byte(data[position : position+item.size])
				if item.size == 4 {
					L.Push(lua.LNumber(math.Float32frombits(order.Uint32(chunk))))
				} else {
					L.Push(lua.LNumber(math.Float64frombits(order.Uint64(chunk))))
				}
				position += item.size
				count++
			case 's':
				need(item.size)
				length := int(getInteger([]byte(data[position:position+item.size]), item.size, little, false))
				position += item.size
				need(length)
				L.Push(lua.LString(data[position : position+length]))
				position += length
				count++
			case 'z':
				end := strings.IndexByte(data[position:], 0)
				if end < 0 {
					L.ArgError(2, "unfinished string for format 'z'")
				}
				L.Push(lua.LString(data[position : position+end]))
				position += end + 1
				count++
			case 'x':
				need(1)
				position++
			}
		}
		L.Push(lua.LNumber(position + 1))
		return count + 1
	})
	return module
}
