package lualib

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
)

func newState(t *testing.T) *lua.LState {
	t.Helper()
	L := lua.NewState(StateOptions(64 << 20))
	for _, open := range []struct {
		name     string
		function lua.LGFunction
	}{
		{lua.BaseLibName, lua.OpenBase},
		{lua.TabLibName, lua.OpenTable},
		{lua.StringLibName, lua.OpenString},
		{lua.MathLibName, lua.OpenMath},
		{lua.CoroutineLibName, lua.OpenCoroutine},
	} {
		L.Push(L.NewFunction(open.function))
		L.Push(lua.LString(open.name))
		L.Call(1, 0)
	}
	Install(L)
	t.Cleanup(L.Close)
	return L
}

func evaluate(t *testing.T, L *lua.LState, source string) string {
	t.Helper()
	if err := L.DoString("return " + source); err != nil {
		return "error: " + err.Error()
	}
	top := L.GetTop()
	parts := make([]string, 0, top)
	for i := 1; i <= top; i++ {
		value := L.Get(i)
		if value.Type() == lua.LTString {
			parts = append(parts, fmt.Sprintf("%q", value.String()))
		} else {
			parts = append(parts, ToString(L, value))
		}
	}
	L.SetTop(0)
	return strings.Join(parts, ",")
}

func TestLua51Results(t *testing.T) {
	L := newState(t)
	cases := map[string]string{
		`string.find("hello world", "o w")`:                         `5,7`,
		`string.find("hello", "l+")`:                                `3,4`,
		`string.find("hello", "x")`:                                 `nil`,
		`string.find("a.b", ".", 1, true)`:                          `2,2`,
		`string.find("abc", "(b)(c)")`:                              `2,3,"b","c"`,
		`string.match("key=value", "(%w+)=(%w+)")`:                  `"key","value"`,
		`string.match("hello", "()ll()")`:                           `3,5`,
		`string.match("THE (quick) fox", "%((%a+)%)")`:              `"quick"`,
		`string.match("f(a(b)c)d", "%b()")`:                         `"(a(b)c)"`,
		`string.match("THE (quick) fox", "%f[%a]%a+", 5)`:           `"quick"`,
		`string.gsub("hello world", "o", "0")`:                      `"hell0 w0rld",2`,
		`string.gsub("hello", "", "-")`:                             `"-h-e-l-l-o-",6`,
		`string.gsub("abc", "%w", "%0%0")`:                          `"aabbcc",3`,
		`string.gsub("abc", "(%w)", { a = "1", b = true })`:         `error: <string>:1: invalid replacement value (a boolean)`,
		`string.gsub("abc", "%w", { a = "1", b = false })`:          `"1bc",3`,
		`string.gsub("x = 1", "(%w+) = (%w+)", "%2 = %1")`:          `"1 = x",1`,
		`string.gsub("abc", "b", function(c) return c:upper() end)`: `"aBc",1`,
		`string.gsub("aaa", "a", "b", 2)`:                           `"bba",2`,
		`string.gsub("^aa", "^a", "b")`:                             `"^aa",0`,
		`string.match("  x", "^%s*(.-)%s*$")`:                       `"x"`,
		`string.match("[]", "[]]")`:                                 `"]"`,
		`string.match("a-b", "[a-]+")`:                              `"a-"`,
		`string.match("x", "(")`:                                    `error: <string>:1: unfinished capture`,
		`string.match("x", "%")`:                                    `error: <string>:1: malformed pattern (ends with '%')`,
		`string.match("x", "[a")`:                                   `error: <string>:1: malformed pattern (missing ']')`,
		`string.rep("ab", 3, ",")`:                                  `"ab,ab,ab"`,
		`string.rep("ab", 0)`:                                       `""`,
		`string.format("%5.1f|%-4d|%03d", 3.14159, 7, 5)`:           `"  3.1|7   |005"`,
		`string.format("%q", 'a"b\\c\n\0')`:                         `"\"a\\\"b\\\\c\\\n\\000\""`,
		`string.format("%x %X %o", 255, 255, 8)`:                    `"ff FF 10"`,
		`string.format("%g %g %g", 100000, 1e20, 0.1)`:              `"100000 1e+20 0.1"`,
		`string.format("%d", 1.5)`:                                  `error: <string>:1: bad argument #2 to format (number has no integer representation)`,
		`string.format("%s %s", nil, true)`:                         `"nil true"`,
		`string.format("%5s|%-5s|%.2s", "ab", "ab", "abc")`:         `"   ab|ab   |ab"`,
		`tostring(1/3)`:                                             `"0.33333333333333"`,
		`tostring(1e20)`:                                            `"1e+20"`,
		`tostring(10)`:                                              `"10"`,
		`tostring(-0)`:                                              `"-0"`,
		`tonumber("  0x10  ")`:                                      `16`,
		`tonumber("1e3")`:                                           `1000`,
		`tonumber(" 12 ")`:                                          `12`,
		`tonumber("12a")`:                                           `nil`,
		`tonumber("inf")`:                                           `nil`,
		`tonumber("ff", 16)`:                                        `255`,
		`tonumber("zz", 36)`:                                        `1295`,
		`tonumber("8", 8)`:                                          `nil`,
		`select("#", unpack({1, 2, 3}))`:                            `3`,
		`table.concat({1, "a", 2.5}, "-")`:                          `"1-a-2.5"`,
		`table.concat({}, "x")`:                                     `""`,
		`table.concat({1, {}, 3})`:                                  `error: <string>:1: invalid value (at index 2) in table for 'concat'`,
	}
	for source, want := range cases {
		got := evaluate(t, L, source)
		if strings.HasPrefix(want, "error: ") && strings.HasPrefix(got, want) {
			continue
		}
		if got != want {
			t.Errorf("%s\n got: %s\nwant: %s", source, got, want)
		}
	}
}

func TestLargeInputs(t *testing.T) {
	L := newState(t)
	checks := []string{
		`local t = {} for i = 1, 200000 do t[i] = "x" end assert(#table.concat(t) == 200000)`,
		`local t = {} for i = 1, 100000 do t[i] = i end assert(select("#", unpack(t)) == 100000)`,
		`local s = string.rep("a", 100000) assert(select("#", s:byte(1, -1)) == 100000)`,
		`local s = string.rep("a", 1000000) assert(s:find("b") == nil) assert(s:match("^(a*)$") == s)`,
		`local s = string.rep("a", 1000000) .. "b" assert(s:match(".-b") == s)`,
		`local s = string.rep("ab", 200000) local n = 0 for _ in s:gmatch("a") do n = n + 1 end assert(n == 200000)`,
		`local t = {} for i = 1, 50000 do t[i] = (i * 7919) % 50000 end table.sort(t) for i = 2, #t do assert(t[i-1] <= t[i]) end`,
		`local t = {} for i = 1, 20000 do t[i] = 20000 - i end table.sort(t, function(a, b) return a > b end) assert(t[1] == 19999)`,
	}
	for _, source := range checks {
		if err := L.DoString(source); err != nil {
			t.Errorf("%s: %v", source, err)
		}
	}
}

func TestInvalidOrderFunction(t *testing.T) {
	L := newState(t)
	err := L.DoString(`local t = {} for i = 1, 100 do t[i] = i % 7 end table.sort(t, function() return true end)`)
	if err == nil || !strings.Contains(err.Error(), "invalid order function for sorting") {
		t.Fatalf("got %v", err)
	}
}

func TestTooManyValues(t *testing.T) {
	L := newState(t)
	err := L.DoString(`local t = {} for i = 1, 300000 do t[i] = i end return unpack(t)`)
	if err == nil || !strings.Contains(err.Error(), "too many values") {
		t.Fatalf("got %v", err)
	}
}

func TestRepChecksMemory(t *testing.T) {
	L := newState(t)
	err := L.DoString(`return string.rep("x", 1e9)`)
	if !lua.IsMemoryLimitError(err) {
		t.Fatalf("got %v", err)
	}
}

func TestYieldAcrossRouterCall(t *testing.T) {
	L := newState(t)
	err := L.DoString(`
		local co = coroutine.create(function()
			table.sort({3, 1, 2}, function(a, b) coroutine.yield() return a < b end)
		end)
		local ok, message = coroutine.resume(co)
		assert(not ok)
		assert(message:find("attempt to yield across a router call"), message)
		local inner = coroutine.wrap(function() coroutine.yield(1) return 2 end)
		assert(inner() == 1)`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRandomPerState(t *testing.T) {
	first, second := newState(t), newState(t)
	if err := first.DoString(`math.randomseed(1) a = math.random(1000000)`); err != nil {
		t.Fatal(err)
	}
	if err := second.DoString(`math.randomseed(1) b = math.random(1000000)`); err != nil {
		t.Fatal(err)
	}
	if first.GetGlobal("a").String() != second.GetGlobal("b").String() {
		t.Fatal("same seed must give the same sequence")
	}
	if err := first.DoString(`for i = 1, 1000 do local v = math.random(3, 5) assert(v >= 3 and v <= 5) end assert(math.random() < 1)`); err != nil {
		t.Fatal(err)
	}
}

func TestPatternHonorsCancellation(t *testing.T) {
	L := newState(t)
	runtime := Install(L)
	runtime.Cancelled = func(L *lua.LState) { L.RaiseError("cancelled") }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	L.SetContext(ctx)
	defer L.RemoveContext()
	started := time.Now()
	err := L.DoString(`local s = string.rep("a", 30000) return s:find(".-.-.-b")`)
	if err == nil {
		t.Fatal("expected cancellation")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("cancellation took too long")
	}
}

// The original gopher-lua matcher is the reference on small inputs where it
// works. Both run the same random patterns and subjects.
func TestPatternMatchesGopherLua(t *testing.T) {
	ours := newState(t)
	reference := lua.NewState()
	defer reference.Close()
	random := rand.New(rand.NewPCG(7, 11))
	atoms := []string{"a", "b", ".", "%a", "%d", "[ab]", "[^a]", "%%", "x", "(", ")", "%s"}
	quantifiers := []string{"", "", "*", "+", "-", "?"}
	subjects := []byte("aab1 b%xa(")
	compared := 0
	for i := 0; i < 4000; i++ {
		var pattern strings.Builder
		if random.IntN(4) == 0 {
			pattern.WriteByte('^')
		}
		for j := 0; j < 1+random.IntN(4); j++ {
			atom := atoms[random.IntN(len(atoms))]
			pattern.WriteString(atom)
			if atom != "(" && atom != ")" {
				pattern.WriteString(quantifiers[random.IntN(len(quantifiers))])
			}
		}
		subject := make([]byte, random.IntN(8))
		for j := range subject {
			subject[j] = subjects[random.IntN(len(subjects))]
		}
		for _, function := range []string{"find", "match", "gsub"} {
			source := fmt.Sprintf("string.%s(%q, %q%s)", function, string(subject), pattern.String(), map[string]string{"gsub": `, "<%0>"`}[function])
			want := evaluate(t, reference, source)
			// gopher-lua returns no value where Lua 5.1 returns nil.
			if strings.HasPrefix(want, "error") || want == "" {
				continue
			}
			compared++
			if got := evaluate(t, ours, source); got != want {
				t.Errorf("%s\n got: %s\nwant: %s", source, got, want)
			}
		}
	}
	if compared < 2000 {
		t.Fatalf("only %d comparisons ran", compared)
	}
}
