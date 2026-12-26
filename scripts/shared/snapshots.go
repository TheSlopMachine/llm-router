package shared

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// snapshotMaximumAge keeps a snapshot younger than this in dev runs.
const snapshotMaximumAge = 24 * time.Hour

// snapshotMaximumBytes caps a downloaded file.
const snapshotMaximumBytes = 8 << 20

const (
	snapshotDownloadAttempts = 4
	snapshotInitialBackoff   = time.Second
)

// dataSnapshot is a public data file the router embeds. The service that
// reads it downloads the same URL every day.
type dataSnapshot struct {
	title string
	url   string
	// path is relative to internal/services.
	path  string
	check func(body []byte) error
}

var dataSnapshots = []dataSnapshot{
	{
		title: "model ranking",
		url:   "https://raw.githubusercontent.com/TheSlopMachine/veritas-llm-rank/main/data/models.csv",
		path:  "ranking/snapshot/models.csv.zst",
		check: checkRankingSnapshot,
	},
	{
		title: "price catalog",
		url:   "https://openrouter.ai/api/v1/models",
		path:  "pricing/snapshot/models.json.zst",
		check: checkPriceSnapshot,
	},
	{
		title: "exchange rates",
		url:   "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-hist-90d.xml",
		path:  "exchangerates/snapshot/rates.xml.zst",
		check: checkRateSnapshot,
	},
}

func (snapshot dataSnapshot) location(root string) string {
	return filepath.Join(root, "internal", "services", filepath.FromSlash(snapshot.path))
}

// DataSnapshotPaths lists the snapshot files the router embeds.
func DataSnapshotPaths(root string) []string {
	paths := make([]string, 0, len(dataSnapshots))
	for _, snapshot := range dataSnapshots {
		paths = append(paths, snapshot.location(root))
	}
	return paths
}

// EnsureDataSnapshots downloads every public data file, checks it, and writes
// it compressed with zstd into its embed directory. Snapshots younger than a
// day are kept unless noSkip is set.
func EnsureDataSnapshots(root string, noSkip bool) error {
	for _, snapshot := range dataSnapshots {
		if err := snapshot.ensure(root, noSkip); err != nil {
			return fmt.Errorf("%s: %w", snapshot.title, err)
		}
	}
	return nil
}

func (snapshot dataSnapshot) ensure(root string, noSkip bool) error {
	path := snapshot.location(root)
	if !noSkip {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < snapshotMaximumAge {
			Stepf("Snapshot up to date, skip: %s", snapshot.title)
			return nil
		}
	}
	Stepf("Downloading snapshot: %s...", snapshot.title)
	body, err := downloadSnapshot(snapshot.url)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if err := snapshot.check(body); err != nil {
		return err
	}
	compressed, err := CompressZstd(body)
	if err != nil {
		return fmt.Errorf("compress: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, compressed, 0644); err != nil {
		return fmt.Errorf("write %s: %w", partial, err)
	}
	return os.Rename(partial, path)
}

func downloadSnapshot(url string) ([]byte, error) {
	return downloadSnapshotWithClient(&http.Client{Timeout: time.Minute}, url, time.Sleep)
}

func downloadSnapshotWithClient(client *http.Client, url string, sleep func(time.Duration)) ([]byte, error) {
	backoff := snapshotInitialBackoff
	var lastError error
	for attempt := 1; attempt <= snapshotDownloadAttempts; attempt++ {
		body, retryable, err := fetchSnapshotOnce(client, url)
		if err == nil {
			return body, nil
		}
		lastError = err
		if !retryable || attempt == snapshotDownloadAttempts {
			break
		}
		sleep(backoff)
		backoff *= 2
	}
	return nil, lastError
}

func fetchSnapshotOnce(client *http.Client, url string) ([]byte, bool, error) {
	response, err := client.Get(url)
	if err != nil {
		return nil, true, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		retryable := response.StatusCode == http.StatusRequestTimeout ||
			response.StatusCode == http.StatusTooManyRequests ||
			response.StatusCode >= http.StatusInternalServerError
		return nil, retryable, fmt.Errorf("status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, snapshotMaximumBytes+1))
	if err != nil {
		return nil, true, err
	}
	if len(body) > snapshotMaximumBytes {
		return nil, false, fmt.Errorf("file exceeds %d bytes", snapshotMaximumBytes)
	}
	return body, false, nil
}

// checkRankingSnapshot refuses a file without the read columns or rows.
func checkRankingSnapshot(body []byte) error {
	reader := csv.NewReader(bytes.NewReader(body))
	header, err := reader.Read()
	if err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	for _, column := range []string{"rank", "id", "name", "openrouter_id", "hf_id"} {
		if !slices.Contains(header, column) {
			return fmt.Errorf("column %q is missing", column)
		}
	}
	if _, err := reader.Read(); err != nil {
		return fmt.Errorf("no rows: %w", err)
	}
	return nil
}

// checkPriceSnapshot refuses a list without a priced model.
func checkPriceSnapshot(body []byte) error {
	var list struct {
		Data []struct {
			Pricing struct {
				Prompt string `json:"prompt"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("read list: %w", err)
	}
	for _, model := range list.Data {
		if model.Pricing.Prompt != "" {
			return nil
		}
	}
	return errors.New("no priced models")
}

// checkRateSnapshot refuses a file without a rate.
func checkRateSnapshot(body []byte) error {
	var file struct {
		Rates []struct {
			Currency string `xml:"currency,attr"`
		} `xml:"Cube>Cube>Cube"`
	}
	if err := xml.Unmarshal(body, &file); err != nil {
		return fmt.Errorf("read rates: %w", err)
	}
	if len(file.Rates) == 0 {
		return errors.New("no rates")
	}
	return nil
}
