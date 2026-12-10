package shared

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// RankingSnapshotURL is the published Veritas ranking the router embeds.
const RankingSnapshotURL = "https://raw.githubusercontent.com/TheSlopMachine/veritas-llm-rank/main/data/models.csv"

// rankingSnapshotMaximumAge keeps a snapshot younger than this in dev runs.
const rankingSnapshotMaximumAge = 24 * time.Hour

// rankingSnapshotMaximumBytes caps the downloaded file.
const rankingSnapshotMaximumBytes = 8 << 20

// rankingSnapshotColumns are the columns the router reads.
var rankingSnapshotColumns = []string{"rank", "id", "name", "openrouter_id", "hf_id"}

// RankingSnapshotPath is where the router embeds the zstd-compressed ranking from.
func RankingSnapshotPath(root string) string {
	return filepath.Join(root, "internal", "services", "ranking", "snapshot", "models.csv.zst")
}

// EnsureRankingSnapshot downloads the Veritas ranking, validates it, and writes
// it compressed with zstd into the embed directory. A snapshot younger than a
// day is kept unless noSkip is set.
func EnsureRankingSnapshot(root string, noSkip bool) error {
	path := RankingSnapshotPath(root)
	legacyPath := filepath.Join(filepath.Dir(path), "models.csv")
	if err := os.Remove(legacyPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove legacy ranking snapshot %s: %w", legacyPath, err)
	}
	if !noSkip {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < rankingSnapshotMaximumAge {
			Stepf("Model ranking snapshot up to date, skip")
			return nil
		}
	}
	Stepf("Downloading model ranking snapshot...")
	client := &http.Client{Timeout: time.Minute}
	response, err := client.Get(RankingSnapshotURL)
	if err != nil {
		return fmt.Errorf("download model ranking: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download model ranking: status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, rankingSnapshotMaximumBytes+1))
	if err != nil {
		return fmt.Errorf("download model ranking: %w", err)
	}
	if len(body) > rankingSnapshotMaximumBytes {
		return fmt.Errorf("download model ranking: file exceeds %d bytes", rankingSnapshotMaximumBytes)
	}
	if err := checkRankingSnapshot(body); err != nil {
		return err
	}
	compressed, err := CompressZstd(body)
	if err != nil {
		return fmt.Errorf("compress model ranking: %w", err)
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

// checkRankingSnapshot refuses a file without the read columns or rows.
func checkRankingSnapshot(body []byte) error {
	reader := csv.NewReader(bytes.NewReader(body))
	header, err := reader.Read()
	if err != nil {
		return fmt.Errorf("read model ranking header: %w", err)
	}
	for _, column := range rankingSnapshotColumns {
		if !slices.Contains(header, column) {
			return fmt.Errorf("model ranking lacks column %q", column)
		}
	}
	if _, err := reader.Read(); err != nil {
		return fmt.Errorf("model ranking has no rows: %w", err)
	}
	return nil
}
