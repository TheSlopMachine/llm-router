// Package exchangerates converts between currencies at the euro reference
// rates of the European Central Bank.
package exchangerates

import (
	"embed"
	"encoding/xml"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
)

// SourceURL is the ECB file with the reference rates of the last 90 days.
const SourceURL = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-hist-90d.xml"

// DatasetName keys the stored download.
const DatasetName = "exchange_rates"

var (
	// ErrInvalidRates reports a rate file the router cannot read.
	ErrInvalidRates = errors.New("invalid exchange rates")
	// ErrNoRate reports a conversion between currencies without a rate.
	ErrNoRate = errors.New("no exchange rate between these currencies")
)

const euro = "EUR"

// The pattern names the files so the committed .keep embeds too: a build
// without a downloaded snapshot still compiles.
//
//go:embed snapshot/*
var snapshotFiles embed.FS

// Service holds the rates in use.
type Service struct {
	*dataset.Service[*Table]
}

// New builds the service. Construction performs no I/O.
func New(database *db.Database) *Service {
	return &Service{dataset.New(database, dataset.Definition[*Table]{
		Name: DatasetName, URL: SourceURL,
		Snapshot: snapshotFiles, SnapshotPath: "snapshot/rates.xml.zst",
		Parse: Parse, Count: (*Table).Currencies,
	})}
}

// Rate returns the number of units of one currency that one unit of another
// buys on a day. An unknown currency fails with ErrNoRate.
func (s *Service) Rate(from, to string, day time.Time) (float64, error) {
	from, to = strings.ToUpper(from), strings.ToUpper(to)
	if from == to {
		return 1, nil
	}
	rate, ok := s.Current().Rate(from, to, day)
	if !ok {
		return 0, fmt.Errorf("%s to %s: %w", from, to, ErrNoRate)
	}
	return rate, nil
}

// dayRates holds the units of each currency one euro buys on a day.
type dayRates struct {
	day   time.Time
	rates map[string]float64
}

// Table holds the reference rates by day, oldest first.
type Table struct {
	days []dayRates
}

// Parse reads an ECB reference rate file. A file without rates fails with
// ErrInvalidRates.
func Parse(body []byte) (*Table, error) {
	var file struct {
		Days []struct {
			Time  string `xml:"time,attr"`
			Rates []struct {
				Currency string  `xml:"currency,attr"`
				Rate     float64 `xml:"rate,attr"`
			} `xml:"Cube"`
		} `xml:"Cube>Cube"`
	}
	if err := xml.Unmarshal(body, &file); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRates, err)
	}
	table := &Table{}
	for _, listed := range file.Days {
		day, err := time.Parse(time.DateOnly, listed.Time)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidRates, err)
		}
		rates := map[string]float64{euro: 1}
		for _, entry := range listed.Rates {
			if entry.Currency == "" || !(entry.Rate > 0) {
				return nil, fmt.Errorf("%w: %s has rate %v for currency %q", ErrInvalidRates, listed.Time, entry.Rate, entry.Currency)
			}
			rates[entry.Currency] = entry.Rate
		}
		if len(rates) == 1 {
			return nil, fmt.Errorf("%w: %s has no rates", ErrInvalidRates, listed.Time)
		}
		table.days = append(table.days, dayRates{day: day, rates: rates})
	}
	if len(table.days) == 0 {
		return nil, fmt.Errorf("%w: no days", ErrInvalidRates)
	}
	sort.Slice(table.days, func(i, j int) bool { return table.days[i].day.Before(table.days[j].day) })
	return table, nil
}

// Currencies counts the currencies of the newest day.
func (table *Table) Currencies() int {
	if table == nil {
		return 0
	}
	return len(table.days[len(table.days)-1].rates)
}

// Rate converts through the euro at the last rates published up to a day.
// The bank publishes none on weekends and holidays. Days before the table
// use its first day.
func (table *Table) Rate(from, to string, day time.Time) (float64, bool) {
	if table == nil {
		return 0, false
	}
	index := sort.Search(len(table.days), func(i int) bool { return table.days[i].day.After(day.UTC()) })
	rates := table.days[max(index-1, 0)].rates
	source, target := rates[from], rates[to]
	if source == 0 || target == 0 {
		return 0, false
	}
	return target / source, true
}
