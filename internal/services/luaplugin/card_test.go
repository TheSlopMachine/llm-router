package luaplugin

import (
	"slices"
	"strings"
	"testing"

	lua "github.com/TheSlopMachine/gopher-lua"
)

func TestCardModalitiesAcceptEmbeddingAndRejectUnknown(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	if err := L.DoString(`return { name = "embed-1", serves = { "embeddings" }, input_modalities = { "text" }, output_modalities = { "embedding" } }`); err != nil {
		t.Fatalf("do string: %v", err)
	}
	card := readCard(L, L.Get(-1), "models[1]", false)
	if !slices.Equal(card.InputModalities, []string{"text"}) {
		t.Fatalf("input modalities: %v", card.InputModalities)
	}
	if !slices.Equal(card.OutputModalities, []string{"embedding"}) {
		t.Fatalf("output modalities: %v", card.OutputModalities)
	}

	if err := L.DoString(`return { name = "bad-1", input_modalities = { "text" }, output_modalities = { "smell" } }`); err != nil {
		t.Fatalf("do string: %v", err)
	}
	L.Push(L.NewFunction(func(L *lua.LState) int {
		readCard(L, L.Get(-1), "models[1]", false)
		return 0
	}))
	L.Push(L.Get(-2))
	if err := L.PCall(1, 0, nil); err == nil || !strings.Contains(err.Error(), "smell") {
		t.Fatalf("expected unknown modality error, got %v", err)
	}
}

func TestBuiltinKitsEmitOutputModalities(t *testing.T) {
	state := lua.NewState()
	defer state.Close()
	load := func(name, source string) {
		t.Helper()
		state.PreloadModule(name, func(L *lua.LState) int {
			fn, err := L.LoadString(source)
			if err != nil {
				t.Fatalf("load %s: %v", name, err)
			}
			L.Push(fn)
			L.Call(0, 1)
			return 1
		})
	}
	for name, source := range map[string]string{
		"ui":       `return { t = function(k) return k end }`,
		"errors":   `return { from_response = function(r) return r end, upstream = function(m) return m end }`,
		"json":     `return { object = function() return {} end, null = {} }`,
		"encoding": `return {}`,
		"text":     `return {}`,
		"time":     `return {}`,
		"jwt":      `return {}`,
		"openai":   string(openaiSource),
		"gemini":   string(geminiSource),
	} {
		load(name, source)
	}

	script := `
local openai = require("openai")
local gemini = require("gemini")
local openCards = openai.cards({ data = {
  { id = "text-embedding-3-small", architecture = { input_modalities = { "text" }, output_modalities = { "embedding" } } },
} })
local gemCards = gemini.cards({ models = {
  { name = "models/gemini-2.5-flash", supportedGenerationMethods = { "generateContent" } },
  { name = "models/text-embedding-004", supportedGenerationMethods = { "embedContent" } },
} })
return {
  openEmbedOut = openCards[1].output_modalities[1],
  gemChatOut = gemCards[1].output_modalities[1],
  gemEmbedIn = gemCards[2].input_modalities[1],
  gemEmbedOut = gemCards[2].output_modalities[1],
}
`
	if err := state.DoString(script); err != nil {
		t.Fatalf("run kits: %v", err)
	}
	result := state.Get(-1).(*lua.LTable)
	for field, want := range map[string]string{
		"openEmbedOut": "embedding",
		"gemChatOut":   "text",
		"gemEmbedIn":   "text",
		"gemEmbedOut":  "embedding",
	} {
		if got := result.RawGetString(field).String(); got != want {
			t.Fatalf("%s: got %q, want %q", field, got, want)
		}
	}
}
