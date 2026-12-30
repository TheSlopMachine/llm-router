package luavalue

import (
	"testing"

	lua "github.com/TheSlopMachine/gopher-lua"
)

func TestParseSizeRejectsOverflowAndNegative(t *testing.T) {
	valid := map[string]int64{
		"128":   128,
		"1KiB":  1024,
		"64GiB": 64 << 30,
	}
	for input, want := range valid {
		got, err := ParseSize(input)
		if err != nil || got != want {
			t.Fatalf("ParseSize(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "-1B", "999999999999TiB", "1e20B", "NaNB", "InfB"} {
		if _, err := ParseSize(bad); err == nil {
			t.Fatalf("ParseSize(%q) succeeded, want error", bad)
		}
	}
}

func TestInt64AcceptsBoundsAboveInt32(t *testing.T) {
	state := lua.NewState()
	defer state.Close()

	table := state.NewTable()
	table.RawSetString("value", lua.LNumber(1<<40))
	options := CheckOptions(state, table, "test", "value")
	if got := options.Int64("value", 0, 0, 1<<53); got != 1<<40 {
		t.Fatalf("Int64() = %d, want %d", got, int64(1<<40))
	}
}
