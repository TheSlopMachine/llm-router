package ranking

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const fixture = `rank,id,name,organization,openrouter_id,hf_id,score_overall
1,gemini-4-hydrogen,Gemini 4 Hydrogen,Google,google/gemini-4-hydrogen,,87.15
2,qwen3-8-27b,Qwen3.8 27B,Alibaba,qwen/qwen3.8-27b,Qwen/Qwen3.8-27B,69.67
3,gemini-3-flash,Gemini 3 Flash,Google,google/gemini-3-flash,,71.58
4,gpt-oss-120b,gpt-oss-120b,OpenAI,openai/gpt-oss-120b,openai/gpt-oss-120b,54.42
5,gemma-3-4b,Gemma 3 4B,Google,google/gemma-3-4b-it,google/gemma-3-4b-it,34.85
6,gpt-4o-2024-11-20,GPT-4o (2024-11-20),OpenAI,openai/gpt-4o-2024-11-20,,33.18
7,gpt-4o,GPT-4o,OpenAI,openai/gpt-4o,,30.00
`

func parseFixture(t *testing.T) *Table {
	t.Helper()
	table, err := Parse(strings.NewReader(fixture))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return table
}

func TestRankMatchesProviderModelNames(t *testing.T) {
	table := parseFixture(t)
	cases := map[string]int{
		"gemini-4-hydrogen":      1,
		"qwen/qwen3.8-27b":       2,
		"Qwen/Qwen3.8-27B":       2,
		"gemini-3-flash-preview": 3,
		"openai/gpt-oss-120b":    4,
		"gpt-oss-120b:free":      4,
		"gemma-3-4b-it":          5,
		"gpt-4o":                 7,
		"gpt-4o-2024-11-20":      6,
		"chatgpt-4o-latest":      0,
		"gemini-embedding-001":   0,
		"whisper-large-v3":       0,
		"":                       0,
	}
	for name, want := range cases {
		rank, ok := table.Rank(name)
		if want == 0 {
			if ok {
				t.Errorf("Rank(%q) = %d, want unranked", name, rank)
			}
			continue
		}
		if !ok || rank != want {
			t.Errorf("Rank(%q) = %d, %v, want %d", name, rank, ok, want)
		}
	}
}

func TestCompareKeepsUnrankedOrderAfterRanked(t *testing.T) {
	table := parseFixture(t)
	names := []string{"tts-1", "gpt-4o", "whisper-1", "gemini-4-hydrogen", "dall-e-3", "qwen/qwen3.8-27b"}
	slices.SortStableFunc(names, table.Compare)
	want := []string{"gemini-4-hydrogen", "qwen/qwen3.8-27b", "gpt-4o", "tts-1", "whisper-1", "dall-e-3"}
	if !slices.Equal(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
}

func TestNilTableRanksNothing(t *testing.T) {
	var table *Table
	if _, ok := table.Rank("gpt-4o"); ok {
		t.Fatal("nil table ranks a model")
	}
	if table.Compare("gpt-4o", "tts-1") != 0 {
		t.Fatal("nil table orders models")
	}
}

func TestParseRejectsUnreadableFiles(t *testing.T) {
	cases := map[string]string{
		"missing column": "rank,id,name,openrouter_id\n1,a,A,a\n",
		"no rows":        "rank,id,name,openrouter_id,hf_id\n",
		"bad rank":       "rank,id,name,openrouter_id,hf_id\nfirst,a,A,,\n",
		"zero rank":      "rank,id,name,openrouter_id,hf_id\n0,a,A,,\n",
	}
	for label, body := range cases {
		if _, err := Parse(strings.NewReader(body)); !errors.Is(err, ErrInvalidTable) {
			t.Errorf("%s: error = %v, want ErrInvalidTable", label, err)
		}
	}
}
