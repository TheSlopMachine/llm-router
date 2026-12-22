package pricing

import (
	"context"
	"errors"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const list = `{"data":[
{"id":"openai/gpt-6.2","canonical_slug":"openai/gpt-6.2-20261221","pricing":{"prompt":"0.000004","completion":"0.00002","input_cache_read":"0.0000004","overrides":[
  {"utc_days":["saturday"],"min_prompt_tokens":1,"prompt":"0.000001","completion":"0.000001"},
  {"utc_start":100,"utc_end":1500,"prompt":"0.000001","completion":"0.000001"},
  {"min_prompt_tokens":272000,"prompt":"0.000008","completion":"0.00003"}]}},
{"id":"qwen/qwen3.8-27b:free","canonical_slug":"qwen/qwen3.8-27b","pricing":{"prompt":"0","completion":"0"}},
{"id":"qwen/qwen3.8-27b","canonical_slug":"qwen/qwen3.8-27b","pricing":{"prompt":"0.000000075","completion":"0.0000003","request":"0.001"}},
{"id":"openrouter/auto","canonical_slug":"openrouter/auto","pricing":{"prompt":"-1","completion":"-1"}}
]}`

func price(value *float64) float64 {
	if value == nil {
		return -1
	}
	return *value
}

func TestFindMatchesProviderModelNames(t *testing.T) {
	catalog, err := Parse([]byte(list))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if catalog.Models() != 2 {
		t.Fatalf("models = %d, want 2", catalog.Models())
	}
	cases := map[string]float64{
		"gpt-6.2": 4, "openai/gpt-6.2": 4, "gpt-6-2-20261221": 4, "gpt-6.2-preview": 4,
		"Qwen/Qwen3.8-27B": 0.075, "qwen3.8-27b:free": 0.075,
		"auto": -1, "gpt-6": -1, "": -1,
	}
	for name, want := range cases {
		var input *float64
		if pricing := catalog.Find(name); pricing != nil {
			input = pricing.Input
		}
		if price(input) != want {
			t.Errorf("Find(%q) input = %v, want %v", name, price(input), want)
		}
	}
	pricing := catalog.Find("gpt-6.2")
	if price(pricing.Output) != 20 || price(pricing.CachedInput) != 0.4 || pricing.CacheWrite != nil || pricing.Currency != "USD" {
		t.Fatalf("pricing = %+v", pricing)
	}
	if len(pricing.Tiers) != 1 || pricing.Tiers[0].Above != 272000 || price(pricing.Tiers[0].Input) != 8 {
		t.Fatalf("tiers = %+v, want the prompt size tier alone", pricing.Tiers)
	}
	if price(catalog.Find("qwen3.8-27b").Request) != 0.001 {
		t.Fatal("the request price is not per request")
	}
}

func TestEmbeddedSnapshotLoads(t *testing.T) {
	service := New(testutil.SetupTestSQLite(t))
	if err := service.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	if service.Status().Source == dataset.SourceNone {
		t.Skip("the build has no snapshot: run make init")
	}
	if service.Current().Models() == 0 {
		t.Fatal("the snapshot prices no models")
	}
}

func TestNilCatalogHasNoPrices(t *testing.T) {
	var catalog *Catalog
	if catalog.Find("gpt-6.2") != (*models.ModelPricing)(nil) || catalog.Models() != 0 {
		t.Fatal("a nil catalog has prices")
	}
}

func TestParseRejectsUnreadableLists(t *testing.T) {
	for _, body := range []string{"<html>", `{"data":[]}`, `{"data":[{"id":"a/b","pricing":{"prompt":"-1","completion":"-1"}}]}`} {
		if _, err := Parse([]byte(body)); !errors.Is(err, ErrInvalidCatalog) {
			t.Errorf("Parse(%s) error = %v, want ErrInvalidCatalog", body, err)
		}
	}
}
