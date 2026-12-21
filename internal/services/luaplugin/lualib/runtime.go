// Package lualib replaces the gopher-lua library functions that break on
// large inputs or differ from Lua 5.1. Install runs once per state.
package lualib

import (
	crand "crypto/rand"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"sync"

	lua "github.com/TheSlopMachine/gopher-lua"

	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// MaxValues is the most values the value stack holds.
const MaxValues = pluginspec.StackValues

// CallFrames is the most Lua call frames of a state.
const CallFrames = pluginspec.CallFrames

// StateOptions are the gopher-lua options every sandbox state uses.
func StateOptions(memoryLimit int64) lua.Options {
	return lua.Options{
		SkipOpenLibs:        true,
		CallStackSize:       CallFrames,
		MinimizeStackMemory: true,
		RegistrySize:        4096,
		RegistryMaxSize:     MaxValues,
		RegistryGrowStep:    4096,
		MemoryLimit:         memoryLimit,
	}
}

// Runtime holds the per-state data of the replaced functions.
type Runtime struct {
	random *rand.Rand

	mutex sync.Mutex
	// routerCalls counts, per thread, the Lua callbacks the router is
	// running. A yield inside one would unwind through Go code.
	routerCalls map[*lua.LState]int

	// Cancelled raises the cancellation error when the call ended. Nil
	// means calls never cancel.
	Cancelled func(L *lua.LState)
}

func newSeededRandom() *rand.Rand {
	var seed [16]byte
	if _, err := crand.Read(seed[:]); err != nil {
		panic(err)
	}
	return rand.New(rand.NewPCG(binary.LittleEndian.Uint64(seed[:8]), binary.LittleEndian.Uint64(seed[8:])))
}

// Install replaces the library functions in the opened base, table,
// string, math and coroutine tables of L.
func Install(L *lua.LState) *Runtime {
	r := &Runtime{random: newSeededRandom(), routerCalls: map[*lua.LState]int{}}
	globals := L.G.Global
	set := func(table *lua.LTable, name string, function lua.LGFunction) {
		table.RawSetString(name, L.NewFunction(function))
	}
	set(globals, "tostring", baseToString)
	set(globals, "tonumber", baseToNumber)
	set(globals, "unpack", r.baseUnpack)
	if table, ok := globals.RawGetString("table").(*lua.LTable); ok {
		set(table, "concat", r.tableConcat)
		set(table, "sort", r.tableSort)
	}
	if text, ok := globals.RawGetString("string").(*lua.LTable); ok {
		set(text, "find", r.stringFind)
		set(text, "match", r.stringMatch)
		set(text, "gmatch", r.stringGmatch)
		set(text, "gsub", r.stringGsub)
		set(text, "rep", r.stringRep)
		set(text, "format", r.stringFormat)
		set(text, "byte", r.stringByte)
		set(text, "char", r.stringChar)
	}
	if numbers, ok := globals.RawGetString("math").(*lua.LTable); ok {
		set(numbers, "random", r.mathRandom)
		set(numbers, "randomseed", r.mathRandomSeed)
	}
	if coroutines, ok := globals.RawGetString("coroutine").(*lua.LTable); ok {
		if yield, ok := coroutines.RawGetString("yield").(*lua.LFunction); ok && yield.IsG {
			original := yield.GFunction
			set(coroutines, "yield", func(L *lua.LState) int {
				if r.inRouterCall(L) {
					L.RaiseError("attempt to yield across a router call")
				}
				return original(L)
			})
		}
	}
	return r
}

func (r *Runtime) inRouterCall(L *lua.LState) bool {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	return r.routerCalls[L] > 0
}

// RouterCall calls the function below nargs arguments on the stack of L, as
// L.Call does, while marking the thread so the callee cannot yield out of it.
func (r *Runtime) RouterCall(L *lua.LState, nargs, nret int) {
	r.mutex.Lock()
	r.routerCalls[L]++
	r.mutex.Unlock()
	defer func() {
		r.mutex.Lock()
		if r.routerCalls[L] <= 1 {
			delete(r.routerCalls, L)
		} else {
			r.routerCalls[L]--
		}
		r.mutex.Unlock()
	}()
	L.Call(nargs, nret)
}

func (r *Runtime) checkCancelled(L *lua.LState) {
	if r.Cancelled == nil {
		return
	}
	if ctx := L.Context(); ctx != nil && ctx.Err() != nil {
		r.Cancelled(L)
	}
}

// reserveValues raises before a function pushes more values than the value
// stack can hold.
func (r *Runtime) reserveValues(L *lua.LState, count int) {
	if count > MaxValues-L.GetTop()-64 {
		L.RaiseError("too many values")
	}
}

func (r *Runtime) mathRandom(L *lua.LState) int {
	switch L.GetTop() {
	case 0:
		L.Push(lua.LNumber(r.random.Float64()))
	case 1:
		upper := checkInteger(L, 1)
		if upper < 1 {
			L.ArgError(1, "interval is empty")
		}
		L.Push(lua.LNumber(1 + r.random.Int64N(int64(upper))))
	case 2:
		lower := checkInteger(L, 1)
		upper := checkInteger(L, 2)
		if lower > upper {
			L.ArgError(2, "interval is empty")
		}
		L.Push(lua.LNumber(int64(lower) + r.random.Int64N(int64(upper)-int64(lower)+1)))
	default:
		L.RaiseError("wrong number of arguments")
	}
	return 1
}

func (r *Runtime) mathRandomSeed(L *lua.LState) int {
	seed := math.Float64bits(float64(L.CheckNumber(1)))
	r.random = rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	return 0
}
