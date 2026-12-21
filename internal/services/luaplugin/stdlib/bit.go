package stdlib

import (
	"math"
	"math/bits"
	"strconv"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// toBit normalizes a number to a 32-bit value the way LuaJIT BitOp does:
// modulo 2^32 after rounding.
func toBit(value float64) uint32 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	value = math.Mod(math.Round(value), 4294967296)
	if value < 0 {
		value += 4294967296
	}
	return uint32(value)
}

func bitArgument(L *lua.LState, index int) uint32 {
	return toBit(float64(L.CheckNumber(index)))
}

func pushBit(L *lua.LState, value uint32) {
	L.Push(lua.LNumber(int32(value)))
}

// OpenBit builds the bit module.
func OpenBit(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	fold := func(name string, initial uint32, combine func(a, b uint32) uint32) {
		function(L, module, name, func(L *lua.LState) int {
			result := bitArgument(L, 1)
			for i := 2; i <= L.GetTop(); i++ {
				result = combine(result, bitArgument(L, i))
			}
			pushBit(L, result)
			return 1
		})
	}
	fold("band", ^uint32(0), func(a, b uint32) uint32 { return a & b })
	fold("bor", 0, func(a, b uint32) uint32 { return a | b })
	fold("bxor", 0, func(a, b uint32) uint32 { return a ^ b })
	function(L, module, "bnot", func(L *lua.LState) int {
		pushBit(L, ^bitArgument(L, 1))
		return 1
	})
	shift := func(name string, apply func(x uint32, n uint) uint32) {
		function(L, module, name, func(L *lua.LState) int {
			pushBit(L, apply(bitArgument(L, 1), uint(bitArgument(L, 2)&31)))
			return 1
		})
	}
	shift("lshift", func(x uint32, n uint) uint32 { return x << n })
	shift("rshift", func(x uint32, n uint) uint32 { return x >> n })
	shift("arshift", func(x uint32, n uint) uint32 { return uint32(int32(x) >> n) })
	shift("rol", func(x uint32, n uint) uint32 { return bits.RotateLeft32(x, int(n)) })
	shift("ror", func(x uint32, n uint) uint32 { return bits.RotateLeft32(x, -int(n)) })
	function(L, module, "bswap", func(L *lua.LState) int {
		pushBit(L, bits.ReverseBytes32(bitArgument(L, 1)))
		return 1
	})
	function(L, module, "tobit", func(L *lua.LState) int {
		pushBit(L, bitArgument(L, 1))
		return 1
	})
	function(L, module, "tohex", func(L *lua.LState) int {
		value := bitArgument(L, 1)
		digits := 8
		if L.GetTop() >= 2 {
			digits = L.CheckInt(2)
		}
		upper := digits < 0
		if upper {
			digits = -digits
		}
		if digits > 8 {
			digits = 8
		}
		text := strconv.FormatUint(uint64(value), 16)
		for len(text) < 8 {
			text = "0" + text
		}
		text = text[8-digits:]
		if upper {
			text = strings.ToUpper(text)
		}
		L.Push(lua.LString(text))
		return 1
	})
	return module
}
