// Package dataset keeps a public data file current: the snapshot embedded at
// build serves first, a daily download replaces it, and the last good
// download survives restarts in the cache file.
package dataset

import (
	"context"
	"crypto/sha256"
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

// Download schedule and bounds.
const (
	refreshInterval = 24 * time.Hour
	retryInterval   = time.Hour
	downloadTimeout = time.Minute
	maximumSize     = 8 << 20
)

// Where the data in use came from.
const (
	SourceDownload = "download"
	SourceSnapshot = "snapshot"
	SourceNone     = "none"
)

// Status describes the data in use.
type Status struct {
	// Source is download, snapshot (embedded at build) or none.
	Source string `json:"source"`
	// Entries counts the entries of the data.
	Entries int `json:"entries"`
	// DownloadedAt is set when Source is download.
	DownloadedAt *time.Time `json:"downloaded_at,omitempty"`
	// Error is the last failed download or load.
	Error string `json:"error,omitempty"`
}

// Definition describes one data file.
type Definition[T any] struct {
	// Name keys the stored download and names the log subsystem.
	Name string
	// URL is the published file. The build embeds the same file.
	URL string
	// Snapshot holds the zstd-compressed file at SnapshotPath. A build
	// without the file has no snapshot.
	Snapshot     fs.FS
	SnapshotPath string
	// Parse reads the file and fails on content the router cannot use.
	Parse func(body []byte) (T, error)
	// Count returns the number of entries.
	Count func(T) int
}

// Service holds the data in use.
type Service[T any] struct {
	definition Definition[T]
	database   *db.Database
	client     *http.Client
	logger     *slog.Logger

	mutex        sync.RWMutex
	data         T
	bodyHash     [sha256.Size]byte
	source       string
	downloadedAt time.Time
	attemptedAt  time.Time
	lastError    string
	listeners    []func(context.Context)
}

// New builds the service. Construction performs no I/O.
func New[T any](database *db.Database, definition Definition[T]) *Service[T] {
	return &Service[T]{
		definition: definition,
		database:   database,
		client:     httpclient.New(downloadTimeout),
		logger:     slog.Default(),
		source:     SourceNone,
	}
}

// SetLogger sets the structured logger (called once from server.New).
func (s *Service[T]) SetLogger(logger *slog.Logger) {
	s.logger = logger.With("subsystem", s.definition.Name)
}

// OnChange registers a callback that runs after a download changes the data.
// Register before Start.
func (s *Service[T]) OnChange(listener func(context.Context)) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.listeners = append(s.listeners, listener)
}

// Current returns the data in use, or the zero value while none is loaded.
func (s *Service[T]) Current() T {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.data
}

// Status reports the data in use.
func (s *Service[T]) Status() Status {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	status := Status{Source: s.source, Error: s.lastError}
	if s.source != SourceNone {
		status.Entries = s.definition.Count(s.data)
	}
	if s.source == SourceDownload {
		downloadedAt := s.downloadedAt
		status.DownloadedAt = &downloadedAt
	}
	return status
}

// Load takes the stored download, else the embedded snapshot. Without both
// the service stays empty until a download succeeds, and the status says so.
func (s *Service[T]) Load(ctx context.Context) error {
	row, err := query.First[record.Dataset](ctx, s.database.Cache, clause.Eq{Column: "name", Value: s.definition.Name})
	switch translated := db.Translate(err); {
	case err == nil:
		data, parseError := s.definition.Parse(row.Body)
		if parseError == nil {
			s.use(data, sha256.Sum256(row.Body), SourceDownload, row.DownloadedAt.UTC())
			return nil
		}
		s.logger.Warn("Stored dataset load fails", "operation", "parse_stored", "error", parseError)
	case !errors.Is(translated, apierrors.ErrNotFound):
		return s.fail(fmt.Errorf("read stored dataset %s: %w", s.definition.Name, translated))
	}
	compressed, err := fs.ReadFile(s.definition.Snapshot, s.definition.SnapshotPath)
	if errors.Is(err, fs.ErrNotExist) {
		_ = s.fail(fmt.Errorf("the build has no %s snapshot", s.definition.Name))
		s.logger.Warn("Dataset snapshot is missing", "operation", "read_snapshot")
		return nil
	}
	if err != nil {
		return s.fail(fmt.Errorf("read %s snapshot: %w", s.definition.Name, err))
	}
	body, err := embedded.Decompress(compressed, maximumSize)
	if err != nil {
		return s.fail(fmt.Errorf("read %s snapshot: %w", s.definition.Name, err))
	}
	data, err := s.definition.Parse(body)
	if err != nil {
		return s.fail(fmt.Errorf("read %s snapshot: %w", s.definition.Name, err))
	}
	s.use(data, sha256.Sum256(body), SourceSnapshot, time.Time{})
	return nil
}

// Start downloads the file when due and every day after, until ctx ends. A
// failed download retries after an hour; the data in use stays.
func (s *Service[T]) Start(ctx context.Context) {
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
				s.logger.Warn("Dataset download fails", "error", err)
			}
		}
	}()
}

// untilDue is the wait before the next download: a day after the last
// download, an hour after a failed attempt, at once without a download.
func (s *Service[T]) untilDue() time.Duration {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	due := s.attemptedAt.Add(retryInterval)
	if s.source == SourceDownload {
		if next := s.downloadedAt.Add(refreshInterval); next.After(due) {
			due = next
		}
	}
	return max(time.Until(due), 0)
}

// Refresh downloads the file, stores it and puts it in use. A file that does
// not parse fails and changes nothing. Listeners run when the file changed.
func (s *Service[T]) Refresh(ctx context.Context) error {
	s.mutex.Lock()
	s.attemptedAt = util.Now()
	s.mutex.Unlock()
	body, err := s.download(ctx)
	if err != nil {
		return s.fail(fmt.Errorf("download %s: %w", s.definition.Name, err))
	}
	data, err := s.definition.Parse(body)
	if err != nil {
		return s.fail(fmt.Errorf("download %s: %w", s.definition.Name, err))
	}
	now := util.Now()
	row := record.Dataset{Name: s.definition.Name, Body: body, DownloadedAt: now}
	if err := query.Create(ctx, s.database.Cache, &row, clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, UpdateAll: true}); err != nil {
		return s.fail(fmt.Errorf("store dataset %s: %w", s.definition.Name, db.Translate(err)))
	}
	bodyHash := sha256.Sum256(body)
	s.mutex.RLock()
	changed := s.source == SourceNone || s.bodyHash != bodyHash
	listeners := append([]func(context.Context){}, s.listeners...)
	s.mutex.RUnlock()
	s.use(data, bodyHash, SourceDownload, now)
	if changed {
		for _, listener := range listeners {
			listener(ctx)
		}
	}
	return nil
}

func (s *Service[T]) download(ctx context.Context) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.definition.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maximumSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maximumSize {
		return nil, fmt.Errorf("file exceeds %d bytes", maximumSize)
	}
	return body, nil
}

func (s *Service[T]) use(data T, bodyHash [sha256.Size]byte, source string, downloadedAt time.Time) {
	s.mutex.Lock()
	s.data = data
	s.bodyHash = bodyHash
	s.source = source
	s.downloadedAt = downloadedAt
	s.lastError = ""
	s.mutex.Unlock()
	s.logger.Debug("Dataset load succeeds", "source", source, "count", s.definition.Count(data))
}

// fail keeps the error for the status and returns it.
func (s *Service[T]) fail(err error) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.lastError = err.Error()
	return err
}

// ClearCache removes the cached download row and reloads the embedded
// snapshot so the service stays operational until the next refresh.
func (s *Service[T]) ClearCache(ctx context.Context) error {
	if s == nil || s.database == nil || s.database.Cache == nil {
		return nil
	}
	if _, err := query.Delete[record.Dataset](ctx, s.database.Cache, clause.Eq{Column: "name", Value: s.definition.Name}); err != nil {
		return fmt.Errorf("clear dataset %s: %w", s.definition.Name, db.Translate(err))
	}
	s.mutex.Lock()
	s.attemptedAt = time.Time{}
	s.mutex.Unlock()
	return s.Load(ctx)
}
