package ranking

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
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

// sortedNames orders a catalog the way every list of the router does.
func sortedNames(table *Table, catalog []models.ModelInfo) (names, unresolved []string) {
	positions, unresolved := table.Positions(catalog)
	order := make([]int, len(catalog))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(first, second int) int { return ComparePositions(positions[first], positions[second]) })
	for _, index := range order {
		names = append(names, catalog[index].Name)
	}
	return names, unresolved
}

func TestPositionsKeepUnrankedOrderAfterRanked(t *testing.T) {
	var catalog []models.ModelInfo
	for _, name := range []string{"tts-1", "gpt-4o", "whisper-1", "gemini-4-hydrogen", "dall-e-3", "qwen/qwen3.8-27b"} {
		catalog = append(catalog, models.ModelInfo{Name: name})
	}
	names, unresolved := sortedNames(parseFixture(t), catalog)
	want := []string{"gemini-4-hydrogen", "qwen/qwen3.8-27b", "gpt-4o", "tts-1", "whisper-1", "dall-e-3"}
	if !slices.Equal(names, want) || len(unresolved) != 0 {
		t.Fatalf("order = %v (unresolved %v), want %v", names, unresolved, want)
	}
}

func TestPositionsPlaceAnchoredModels(t *testing.T) {
	like := func(target string) *models.RankAnchor { return &models.RankAnchor{Like: target} }
	before := func(target string) *models.RankAnchor { return &models.RankAnchor{Before: target} }
	after := func(target string) *models.RankAnchor { return &models.RankAnchor{After: target} }
	catalog := []models.ModelInfo{
		{Name: "unknown"},
		{Name: "loop-one", Rank: like("loop-two")},
		{Name: "loop-two", Rank: after("loop-one")},
		{Name: "lost", Rank: like("nobody-knows-it")},
		{Name: "after-flash", Rank: after("google/gemini-3-flash")},
		{Name: "gpt-oss-120b"},
		{Name: "chain-top", Rank: before("like-flash")},
		{Name: "like-flash", Rank: like("Gemini 3 Flash")},
		{Name: "chain-end", Rank: after("LIKE.FLASH")},
		{Name: "second-like-flash", Rank: like("gemini-3-flash")},
		{Name: "before-flash", Rank: before("gemini-3-flash")},
		{Name: "gemini-3-flash"},
		{Name: "best", Rank: before("gemini-4-hydrogen")},
		{Name: "gemini-4-hydrogen"},
		// The ranking knows the model, so its anchor counts for nothing.
		{Name: "qwen3-8-27b", Rank: after("gpt-oss-120b")},
	}
	names, unresolved := sortedNames(parseFixture(t), catalog)
	want := []string{
		"best", "gemini-4-hydrogen", "qwen3-8-27b",
		"before-flash", "gemini-3-flash", "chain-top", "like-flash", "second-like-flash", "chain-end", "after-flash",
		"gpt-oss-120b", "unknown", "loop-one", "loop-two", "lost",
	}
	if !slices.Equal(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}
	if wantLost := []string{"loop-one", "loop-two", "lost"}; !slices.Equal(unresolved, wantLost) {
		t.Errorf("unresolved = %v, want %v", unresolved, wantLost)
	}
}

func TestNilTableRanksNothing(t *testing.T) {
	var table *Table
	if _, ok := table.Rank("gpt-4o"); ok {
		t.Fatal("nil table ranks a model")
	}
	positions, unresolved := table.Positions([]models.ModelInfo{{Name: "gpt-4o"}, {Name: "x", Rank: &models.RankAnchor{Like: "gpt-4o"}}})
	if !slices.Equal(positions, []float64{0, 0}) || len(unresolved) != 0 {
		t.Fatalf("nil table places models: %v, unresolved %v", positions, unresolved)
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
