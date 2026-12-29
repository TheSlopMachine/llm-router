package luavalue

import "testing"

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
