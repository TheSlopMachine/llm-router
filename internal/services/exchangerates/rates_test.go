package exchangerates

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const file = `<?xml version="1.0" encoding="UTF-8"?>
<gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01" xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref">
<gesmes:subject>Reference rates</gesmes:subject>
<Cube>
<Cube time="2026-12-21"><Cube currency="USD" rate="1.10"/><Cube currency="CNY" rate="7.70"/></Cube>
<Cube time="2026-12-18"><Cube currency="USD" rate="1.00"/><Cube currency="CNY" rate="8.00"/></Cube>
</Cube></gesmes:Envelope>`

func TestRateUsesTheLastPublishedDay(t *testing.T) {
	table, err := Parse([]byte(file))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if table.Currencies() != 3 {
		t.Fatalf("currencies = %d, want 3 with the euro", table.Currencies())
	}
	for _, testCase := range []struct {
		from, to, at string
		want         float64
	}{
		{"CNY", "USD", "2026-12-21T09:00:00Z", 1.10 / 7.70},
		{"CNY", "USD", "2026-12-20T23:59:00Z", 1.0 / 8.0},
		{"CNY", "USD", "2026-12-18T00:00:00Z", 1.0 / 8.0},
		{"CNY", "USD", "2020-01-01T00:00:00Z", 1.0 / 8.0},
		{"EUR", "USD", "2027-03-01T00:00:00Z", 1.10},
		{"USD", "EUR", "2026-12-21T00:00:00Z", 1 / 1.10},
	} {
		at, err := time.Parse(time.RFC3339, testCase.at)
		if err != nil {
			t.Fatal(err)
		}
		rate, ok := table.Rate(testCase.from, testCase.to, at)
		if !ok || math.Abs(rate-testCase.want) > 1e-12 {
			t.Errorf("%s to %s at %s = %v, %v, want %v", testCase.from, testCase.to, testCase.at, rate, ok, testCase.want)
		}
	}
	if _, ok := table.Rate("XAU", "USD", time.Now()); ok {
		t.Fatal("an unknown currency has a rate")
	}
	if _, ok := (*Table)(nil).Rate("CNY", "USD", time.Now()); ok {
		t.Fatal("a nil table has rates")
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
	if rate, err := service.Rate("cny", "usd", time.Now()); err != nil || rate <= 0 {
		t.Fatalf("CNY to USD = %v, %v", rate, err)
	}
}

func TestParseRejectsUnreadableFiles(t *testing.T) {
	for _, body := range []string{
		"not xml", "<Envelope></Envelope>",
		`<Envelope><Cube><Cube time="2026-12-21"></Cube></Cube></Envelope>`,
		`<Envelope><Cube><Cube time="2026-12-21"><Cube currency="USD" rate="0"/></Cube></Cube></Envelope>`,
		`<Envelope><Cube><Cube time="today"><Cube currency="USD" rate="1"/></Cube></Cube></Envelope>`,
	} {
		if _, err := Parse([]byte(body)); !errors.Is(err, ErrInvalidRates) {
			t.Errorf("Parse(%s) error = %v, want ErrInvalidRates", body, err)
		}
	}
}
