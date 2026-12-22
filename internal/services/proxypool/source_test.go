package proxypool

import (
	"maps"
	"testing"
)

func TestSourceNames(t *testing.T) {
	names := sourceNames([]string{"author/alpha-list:alpha", "author/shared-list:shared", "other/shared-list:shared"})
	want := map[string]string{
		"author/alpha-list:alpha":   "alpha",
		"author/shared-list:shared": "author/shared-list:shared",
		"other/shared-list:shared":  "other/shared-list:shared",
	}
	if !maps.Equal(names, want) {
		t.Fatalf("source names are %v, want %v", names, want)
	}
}
