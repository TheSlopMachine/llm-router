package ranking

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/embedded"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/netguard/httpclient"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

// SourceURL is the published Veritas ranking. The build embeds the same
// file as the snapshot.
const SourceURL = "https://raw.githubusercontent.com/TheSlopMachine/veritas-llm-rank/main/data/models.csv"

// Download bounds.
const (
	refreshInterval     = 24 * time.Hour
	retryInterval       = time.Hour
	downloadTimeout     = time.Minute
	maximumDownloadSize = 8 << 20
	snapshotPath        = "snapshot/models.csv.zst"
	modelRankingRowID   = 1
)

// Where the ranking in use came from.
const (
	SourceDownload = "download"
	SourceSnapshot = "snapshot"
	SourceNone     = "none"
)

// The pattern names the files so the committed .keep embeds too: a build
// without a downloaded snapshot still compiles.
//
//go:embed snapshot/*
var snapshotFiles embed.FS

// Status describes the ranking in use.
type Status struct {
	// Source is download, snapshot (embedded at build) or none.
	Source string `json:"source"`
	// Models counts the ranked models.
	Models int `json:"models"`
	// DownloadedAt is set when Source is download.
	DownloadedAt *time.Time `json:"downloaded_at,omitempty"`
	// Error is the last failed download or load.
	Error string `json:"error,omitempty"`
}

// Service holds the ranking in use: the last download stored in the cache
// file, else the snapshot embedded at build. A daily download replaces it.
type Service struct {
	database *db.Database
	client   *http.Client
	url      string
	snapshot fs.FS
	logger   *slog.Logger

	mu           sync.RWMutex
	table        *Table
	bodyHash     [sha256.Size]byte
	hasBody      bool
	source       string
	downloadedAt time.Time
	attemptedAt  time.Time
	lastError    string
	listeners    []func(context.Context)
}

// New builds the service. Construction performs no I/O.
func New(database *db.Database) *Service {
	return &Service{
		database: database,
		client:   httpclient.New(downloadTimeout),
		url:      SourceURL,
		snapshot: snapshotFiles,
		source:   SourceNone,
	}
}

// SetLogger sets the structured logger (called once from server.New).
func (s *Service) SetLogger(logger *slog.Logger) { s.logger = logger }

func (s *Service) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

// OnChange registers a callback that runs after a download changes the
// ranking. Register before Start.
func (s *Service) OnChange(listener func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, listener)
}

// Current returns the ranking in use; nil while none is loaded.
func (s *Service) Current() *Table {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.table
}

// Status reports the ranking in use.
func (s *Service) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	status := Status{Source: s.source, Models: s.table.Models(), Error: s.lastError}
	if s.source == SourceDownload {
		downloadedAt := s.downloadedAt
		status.DownloadedAt = &downloadedAt
	}
	return status
}

// Load takes the stored download, else the embedded snapshot. A build
// without a snapshot and no stored download leaves the ranking empty: the
// status says so and nothing sorts until a download succeeds.
func (s *Service) Load(ctx context.Context) error {
	row, err := query.First[record.ModelRanking](ctx, s.database.Cache, clause.Eq{Column: "id", Value: modelRankingRowID})
	switch translated := db.Translate(err); {
	case err == nil:
		table, parseError := Parse(bytes.NewReader([]byte(row.Body)))
		if parseError == nil {
			s.use(table, sha256.Sum256([]byte(row.Body)), SourceDownload, row.DownloadedAt.UTC())
			s.log().Debug("Model ranking load succeeds", "subsystem", "ranking", "source", SourceDownload, "count", table.Models())
			return nil
		}
		s.log().Warn("Model ranking load fails", "subsystem", "ranking", "operation", "parse_stored", "error", parseError)
	case !errors.Is(translated, apierrors.ErrNotFound):
		s.fail(fmt.Errorf("read stored ranking: %w", translated))
		return translated
	}
	compressed, err := fs.ReadFile(s.snapshot, snapshotPath)
	if errors.Is(err, fs.ErrNotExist) {
		s.fail(errors.New("the build has no ranking snapshot"))
		s.log().Warn("Model ranking load fails", "subsystem", "ranking", "operation", "read_snapshot", "error", err)
		return nil
	}
	if err != nil {
		s.fail(fmt.Errorf("read ranking snapshot: %w", err))
		return err
	}
	body, err := embedded.Decompress(compressed, maximumDownloadSize)
	if err != nil {
		s.fail(fmt.Errorf("read ranking snapshot: %w", err))
		return err
	}
	table, err := Parse(bytes.NewReader(body))
	if err != nil {
		s.fail(fmt.Errorf("read ranking snapshot: %w", err))
		return err
	}
	s.use(table, sha256.Sum256(body), SourceSnapshot, time.Time{})
	s.log().Debug("Model ranking load succeeds", "subsystem", "ranking", "source", SourceSnapshot, "count", table.Models())
	return nil
}

// Start downloads the ranking when due and every day after, until ctx ends.
// A failed download retries after an hour; the ranking in use stays.
func (s *Service) Start(ctx context.Context) {
	go func() {
		for {
			timer := time.NewTimer(s.untilDue())
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
				s.log().Warn("Model ranking download fails", "subsystem", "ranking", "error", err)
			}
		}
	}()
}

// untilDue is the wait before the next download: a day after the last
// download, an hour after a failed attempt, at once without a download.
func (s *Service) untilDue() time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	due := s.attemptedAt.Add(retryInterval)
	if s.source == SourceDownload {
		if next := s.downloadedAt.Add(refreshInterval); next.After(due) {
			due = next
		}
	}
	return max(time.Until(due), 0)
}

// Refresh downloads the ranking, stores it in the cache file and puts it in
// use. A file that does not parse fails and changes nothing. Listeners run
// when the ranking changed.
func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	s.attemptedAt = util.Now()
	s.mu.Unlock()
	body, err := s.download(ctx)
	if err != nil {
		s.fail(err)
		return err
	}
	table, err := Parse(bytes.NewReader(body))
	if err != nil {
		s.fail(err)
		return err
	}
	now := util.Now()
	row := record.ModelRanking{ID: modelRankingRowID, Body: string(body), DownloadedAt: now}
	if err := query.Create(ctx, s.database.Cache, &row, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		translated := fmt.Errorf("store ranking: %w", db.Translate(err))
		s.fail(translated)
		return translated
	}
	bodyHash := sha256.Sum256(body)
	s.mu.RLock()
	changed := !s.hasBody || s.bodyHash != bodyHash
	listeners := append([]func(context.Context){}, s.listeners...)
	s.mu.RUnlock()
	s.use(table, bodyHash, SourceDownload, now)
	s.log().Info("Model ranking download succeeds", "subsystem", "ranking", "count", table.Models())
	if changed {
		for _, listener := range listeners {
			listener(ctx)
		}
	}
	return nil
}

func (s *Service) download(ctx context.Context) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, fmt.Errorf("build ranking request: %w", err)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("download ranking: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download ranking: status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maximumDownloadSize+1))
	if err != nil {
		return nil, fmt.Errorf("download ranking: %w", err)
	}
	if len(body) > maximumDownloadSize {
		return nil, fmt.Errorf("download ranking: file exceeds %d bytes", maximumDownloadSize)
	}
	return body, nil
}

func (s *Service) use(table *Table, bodyHash [sha256.Size]byte, source string, downloadedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.table = table
	s.bodyHash = bodyHash
	s.hasBody = true
	s.source = source
	s.downloadedAt = downloadedAt
	s.lastError = ""
}

func (s *Service) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = err.Error()
}
