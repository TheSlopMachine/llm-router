package lualib

import (
	"math/bits"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
)

func (r *Runtime) tableConcat(L *lua.LState) int {
	table := L.CheckTable(1)
	separator := optString(L, 2, "")
	first := optInteger(L, 3, 1)
	last := optInteger(L, 4, table.Len())
	if first > last {
		L.Push(lua.LString(""))
		return 1
	}
	size := 0
	for i := first; i <= last; i++ {
		switch value := table.RawGetInt(i).(type) {
		case lua.LString:
			size += len(value)
		case lua.LNumber:
			size += 24
		default:
			L.RaiseError("invalid value (at index %d) in table for 'concat'", i)
		}
		if i < last {
			size += len(separator)
		}
	}
	L.CheckAllocation(int64(size))
	var output strings.Builder
	output.Grow(size)
	for i := first; i <= last; i++ {
		switch value := table.RawGetInt(i).(type) {
		case lua.LString:
			output.WriteString(string(value))
		case lua.LNumber:
			output.WriteString(FormatNumber(float64(value)))
		}
		if i < last {
			output.WriteString(separator)
		}
	}
	L.AccountBytes(int64(output.Len()) + 16)
	L.Push(lua.LString(output.String()))
	return 1
}

func (r *Runtime) baseUnpack(L *lua.LState) int {
	table := L.CheckTable(1)
	first := optInteger(L, 2, 1)
	last := optInteger(L, 3, table.Len())
	if first > last {
		return 0
	}
	count := last - first + 1
	r.reserveValues(L, count)
	for i := first; i <= last; i++ {
		L.Push(table.RawGetInt(i))
	}
	return count
}

// The sort is an introsort: Lua's quicksort with median of three and the
// same bounds checks that detect inconsistent comparators, plus a heapsort
// once the depth passes 2*log2(n), so no input can make it quadratic.
type sorter struct {
	runtime  *Runtime
	L        *lua.LState
	table    *lua.LTable
	function *lua.LFunction
}

func (s *sorter) get(i int) lua.LValue { return s.table.RawGetInt(i) }

func (s *sorter) set(i int, value lua.LValue) { s.table.RawSetInt(i, value) }

func (s *sorter) swap(i, j int) {
	a, b := s.get(i), s.get(j)
	s.set(i, b)
	s.set(j, a)
}

func (s *sorter) less(a, b lua.LValue) bool {
	if s.function != nil {
		s.L.Push(s.function)
		s.L.Push(a)
		s.L.Push(b)
		s.runtime.RouterCall(s.L, 2, 1)
		result := lua.LVAsBool(s.L.Get(-1))
		s.L.Pop(1)
		return result
	}
	return s.L.LessThan(a, b)
}

func (s *sorter) invalid() {
	s.L.RaiseError("invalid order function for sorting")
}

func (s *sorter) sort(low, high, depth int) {
	for low < high {
		s.runtime.checkCancelled(s.L)
		if depth == 0 {
			s.heapsort(low, high)
			return
		}
		depth--
		// Order a[low], a[middle], a[high] and use the middle as the pivot.
		if s.less(s.get(high), s.get(low)) {
			s.swap(low, high)
		}
		if high-low == 1 {
			return
		}
		middle := (low + high) / 2
		if s.less(s.get(middle), s.get(low)) {
			s.swap(middle, low)
		} else if s.less(s.get(high), s.get(middle)) {
			s.swap(middle, high)
		}
		if high-low == 2 {
			return
		}
		pivot := s.get(middle)
		s.swap(middle, high-1)
		i, j := low, high-1
		for {
			for i++; s.less(s.get(i), pivot); i++ {
				if i >= high {
					s.invalid()
				}
			}
			for j--; s.less(pivot, s.get(j)); j-- {
				if j <= low {
					s.invalid()
				}
			}
			if j < i {
				break
			}
			s.swap(i, j)
		}
		s.swap(high-1, i)
		// Recurse into the smaller half and loop over the larger one, so
		// the Go stack stays logarithmic.
		if i-low < high-i {
			s.sort(low, i-1, depth)
			low = i + 1
		} else {
			s.sort(i+1, high, depth)
			high = i - 1
		}
	}
}

func (s *sorter) heapsort(low, high int) {
	count := high - low + 1
	for root := count/2 - 1; root >= 0; root-- {
		s.siftDown(low, root, count)
	}
	for end := count - 1; end > 0; end-- {
		s.swap(low, low+end)
		s.siftDown(low, 0, end)
	}
}

func (s *sorter) siftDown(low, root, count int) {
	for {
		child := 2*root + 1
		if child >= count {
			return
		}
		if child+1 < count && s.less(s.get(low+child), s.get(low+child+1)) {
			child++
		}
		if !s.less(s.get(low+root), s.get(low+child)) {
			return
		}
		s.swap(low+root, low+child)
		root = child
	}
}

func (r *Runtime) tableSort(L *lua.LState) int {
	table := L.CheckTable(1)
	var function *lua.LFunction
	if L.Get(2) != lua.LNil {
		function = L.CheckFunction(2)
	}
	count := table.Len()
	if count < 2 {
		return 0
	}
	s := &sorter{runtime: r, L: L, table: table, function: function}
	s.sort(1, count, 2*bits.Len(uint(count)))
	return 0
}
