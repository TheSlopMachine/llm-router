package spec

import (
	"regexp"
	"strings"
	"testing"

	lua "github.com/TheSlopMachine/gopher-lua"
)

var (
	stringLiterals = regexp.MustCompile(`"[^"]*"`)
	typeNames      = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*(\??:)?`)
	declaredTypes  = regexp.MustCompile(`(?m)^---@(?:class|alias) ([A-Za-z_]+)`)
	typeLines      = regexp.MustCompile(`(?m)^---@(?:field (?:\[integer\]|\S+)|alias \S+|class \S+:) (.+)$`)
)

func TestStubsAreValidLua(t *testing.T) {
	state := lua.NewState()
	defer state.Close()
	for name, source := range Stubs() {
		if err := state.DoString(source); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStubsDeclareEveryTypeOnce(t *testing.T) {
	known := map[string]bool{
		"fun": true, "any": true, "nil": true, "boolean": true, "string": true, "number": true,
		"integer": true, "table": true, "function": true, "false": true, "true": true,
	}
	files := Stubs()
	for name, source := range files {
		for _, match := range declaredTypes.FindAllStringSubmatch(source, -1) {
			if known[match[1]] {
				t.Errorf("%s declares %s twice", name, match[1])
			}
			known[match[1]] = true
		}
	}
	for name, source := range files {
		for _, line := range typeLines.FindAllStringSubmatch(source, -1) {
			for _, word := range typeNames.FindAllString(stringLiterals.ReplaceAllString(line[1], ""), -1) {
				if !strings.HasSuffix(word, ":") && !known[word] {
					t.Errorf("%s refers to the unknown type %s in %q", name, word, line[0])
				}
			}
		}
	}
}

func TestStubsHoldEveryMember(t *testing.T) {
	files := Stubs()
	for _, module := range Modules {
		for _, member := range module.Members {
			name, _, _ := strings.Cut(member.Name, ".")
			if !strings.Contains(files[module.Name+".lua"], "---@field "+name+" ") {
				t.Errorf("%s.lua misses %s", module.Name, member.Name)
			}
		}
	}
	for _, widget := range Widgets {
		if !strings.Contains(files["ui.lua"], "---@field "+widget.Name+" ") {
			t.Errorf("ui.lua misses the widget %s", widget.Name)
		}
	}
}
