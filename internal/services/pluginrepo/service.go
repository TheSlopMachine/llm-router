// Package pluginrepo manages external plugin repositories (the plugin store).
// Repositories are either Git repositories accessed via go-git or simple
// index.json HTTP URLs; repository data and parsed version metadata are cached
// in cache.db.
package pluginrepo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/netguard/httpclient"
	"github.com/TheSlopMachine/llm-router/internal/repository"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	RepoKindGit   = "git"
	RepoKindIndex = "index"

	indexRequestTimeout = 30 * time.Second
	gitHeaderTimeout    = 30 * time.Second
	gitSyncTimeout      = 90 * time.Second
)

// ErrBuiltinRepoProtected is returned when removing a built-in repository.
var ErrBuiltinRepoProtected = errors.New("built-in repository cannot be removed")

// BuiltinRepo is one code-defined repository.
type BuiltinRepo struct {
	Kind   string
	Source string
	Index  string
}

// BuiltinRepos lists repositories seeded in code on every startup.
var BuiltinRepos = []BuiltinRepo{
	{
		Kind:   RepoKindGit,
		Source: "https://github.com/TheSlopMachine/llm-router-store",
	},
}

// RepoRef identifies one repository.
type RepoRef struct {
	ID       string
	Kind     string
	IndexURL string
}

// RepoFile is one plugin file inside a repository.
type RepoFile struct {
	Path string
	URL  string
}

// RepoRecord is the stored repository row.
type RepoRecord struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	IndexURL    string     `json:"index_url"`
	SourceURL   string     `json:"source_url"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Builtin     bool       `json:"builtin"`
	AddedAt     time.Time  `json:"added_at"`
	SyncedAt    *time.Time `json:"synced_at,omitempty"`
}

// RepoVersion is one cached plugin version entry (from a Git commit or index).
type RepoVersion struct {
	RepoID           string `json:"repo_id"`
	Path             string `json:"path"`
	CommitHash       string `json:"commit"`
	PluginID         string `json:"plugin_id"`
	Version          string `json:"version"`
	PluginAPIVersion string `json:"plugin_api_version"`
	DisplayName      string `json:"display_name"`
	Author           string `json:"author"`
	Description      string `json:"description"`
	// Permissions are what the manifest requests: Libraries holds version
	// ranges. luaplugin.ResolvePermissions tells what an install locks.
	Permissions   *luaplugin.Permissions      `json:"permissions"`
	Compatibility *luaplugin.APICompatibility `json:"compatibility,omitempty"`
	Subsystems    []string                    `json:"subsystems"`
	IconURL       string                      `json:"icon_url"`
	CommittedAt   time.Time                   `json:"committed_at"`
	CommitMessage string                      `json:"commit_message"`
	Error         string                      `json:"error,omitempty"`
}

// IndexDoc is a fetched index: display info plus resolved plugin files.
type IndexDoc struct {
	Title       string
	Description string
	Files       []RepoFile
}

// indexProvider fetches plugin files from an index.json listing bare file
// names. File URLs resolve against the index directory.
type indexProvider struct {
	mu     sync.RWMutex
	client *http.Client
	logger *slog.Logger
}

func (p *indexProvider) httpClient() *http.Client {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.client
}

func (p *indexProvider) setClient(client *http.Client) {
	p.mu.Lock()
	p.client = client
	p.mu.Unlock()
}

type syncFlight struct {
	done chan struct{}
	err  error
}

type cachedRepoLibraries struct {
	headCommit string
	syncedAt   time.Time
	libraries  []luaplugin.Library
}

// Service owns repository records in plugin_repositories and cached repository
// state in cache.db.
type Service struct {
	index     *indexProvider
	sqlite    *repository.GormRepository[record.PluginRepository]
	cache     *gorm.DB
	describer DescribeFunc
	logger    *slog.Logger

	clientMu         sync.RWMutex
	customHTTPClient *http.Client
	gitClient        *http.Client
	directIPv6       netguard.IPv6Setting

	syncMu      sync.Mutex
	syncFlights map[string]*syncFlight
	syncTimeout time.Duration

	libMu    sync.RWMutex
	libCache map[string]cachedRepoLibraries
}

// New constructs a pluginrepo Service on the SQLite handles.
func New(sqliteDatabase *db.Database) *Service {
	service := &Service{
		index:       &indexProvider{client: httpclient.NewWithIPv6(indexRequestTimeout, nil)},
		gitClient:   httpclient.NewStreamingWithIPv6(gitHeaderTimeout, nil),
		syncFlights: map[string]*syncFlight{},
		syncTimeout: gitSyncTimeout,
		libCache:    map[string]cachedRepoLibraries{},
	}
	if sqliteDatabase != nil {
		if sqliteDatabase.Handle != nil {
			service.sqlite = repository.NewGormRepository[record.PluginRepository](sqliteDatabase.Handle, "id")
		}
		service.cache = sqliteDatabase.Cache
	}
	return service
}

// SetLogger wires structured logging.
func (s *Service) SetLogger(logger *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = logger
	if s.index != nil {
		s.index.logger = logger
	}
}

// SetDescriber wires plugin registration inspection for cached metadata.
func (s *Service) SetDescriber(describer DescribeFunc) {
	if s == nil {
		return
	}
	s.describer = describer
}

// SetDirectIPv6 wires the network family setting for repository fetches.
func (s *Service) SetDirectIPv6(setting netguard.IPv6Setting) {
	if s == nil {
		return
	}
	s.clientMu.Lock()
	s.directIPv6 = setting
	if s.customHTTPClient == nil {
		if s.index != nil {
			s.index.setClient(httpclient.NewWithIPv6(indexRequestTimeout, setting))
		}
		s.gitClient = httpclient.NewStreamingWithIPv6(gitHeaderTimeout, setting)
	}
	s.clientMu.Unlock()
}

// SetHTTPClient overrides the HTTP client used for both index and Git repositories.
// Passing nil is ignored so the default netguard-backed clients remain active.
func (s *Service) SetHTTPClient(client *http.Client) {
	if s == nil || client == nil {
		return
	}
	s.clientMu.Lock()
	s.customHTTPClient = client
	if s.index != nil {
		s.index.setClient(client)
	}
	s.gitClient = client
	s.clientMu.Unlock()
}

func (s *Service) httpClientForGit() *http.Client {
	s.clientMu.RLock()
	defer s.clientMu.RUnlock()
	if s.gitClient != nil {
		return s.gitClient
	}
	return defaultGitHTTPClient
}

func (s *Service) effectiveSyncTimeout() time.Duration {
	s.syncMu.Lock()
	timeout := s.syncTimeout
	s.syncMu.Unlock()
	if timeout <= 0 {
		return gitSyncTimeout
	}
	return timeout
}

func (s *Service) invalidateLibraries(id string) {
	s.libMu.Lock()
	delete(s.libCache, id)
	s.libMu.Unlock()
}

func (s *Service) invalidateAllLibraries() {
	s.libMu.Lock()
	clear(s.libCache)
	s.libMu.Unlock()
}

func (s *Service) requireCache() (*gorm.DB, error) {
	if s == nil || s.cache == nil {
		return nil, fmt.Errorf("pluginrepo cache handle is not configured")
	}
	return s.cache, nil
}

func (s *Service) referenceOf(value *RepoRecord) RepoRef {
	return RepoRef{ID: value.ID, Kind: value.Kind, IndexURL: value.IndexURL}
}

// List returns all added repositories sorted by ID, enriched with cached sync timestamps.
func (s *Service) List() ([]*RepoRecord, error) {
	records, err := s.listRecords()
	if err != nil {
		return nil, err
	}
	if s.cache != nil {
		states, err := query.Find[record.PluginRepoSyncState](context.Background(), s.cache)
		if err == nil {
			byID := make(map[string]*time.Time, len(states))
			for _, state := range states {
				byID[state.RepoID] = state.SyncedAt
			}
			for _, rec := range records {
				rec.SyncedAt = byID[rec.ID]
			}
		}
	}
	return records, nil
}

// Get returns one repository by ID.
func (s *Service) Get(id string) (*RepoRecord, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return nil, err
	}
	if s.cache != nil {
		state, err := query.First[record.PluginRepoSyncState](
			context.Background(), s.cache,
			clause.Eq{Column: "repo_id", Value: id},
		)
		if err == nil {
			rec.SyncedAt = state.SyncedAt
		}
	}
	return rec, nil
}

func repositoryIDForIndex(indexURL string) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(indexURL))
	return "index/" + slugURL(indexURL) + "-" + strconv.FormatUint(uint64(sum.Sum32()), 16)
}

func repositoryIDForGit(sourceURL string) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(sourceURL))
	return "git/" + slugURL(sourceURL) + "-" + strconv.FormatUint(uint64(sum.Sum32()), 16)
}

func canonicalGitURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("invalid repository url")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	parsed.RawQuery = ""
	cleaned := strings.TrimRight(parsed.String(), "/")
	return cleaned, nil
}

func comparableRepoURL(raw string) string {
	cleaned, err := canonicalGitURL(raw)
	if err != nil {
		return strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
	}
	return strings.TrimSuffix(cleaned, ".git")
}

func matchesBuiltinGitSource(rawURL string, builtin BuiltinRepo) bool {
	if builtin.Kind != RepoKindGit || strings.TrimSpace(rawURL) == "" {
		return false
	}
	return strings.EqualFold(comparableRepoURL(rawURL), comparableRepoURL(builtin.Source))
}

func isOfficialStoreIndexURL(rawIndexURL string, builtin BuiltinRepo) bool {
	if builtin.Kind != RepoKindGit || strings.TrimSpace(rawIndexURL) == "" {
		return false
	}
	sourceURL, err := url.Parse(comparableRepoURL(builtin.Source))
	if err != nil || !strings.EqualFold(sourceURL.Host, "github.com") {
		return false
	}
	indexURL, err := url.Parse(strings.TrimSpace(rawIndexURL))
	if err != nil || !strings.EqualFold(indexURL.Host, "raw.githubusercontent.com") {
		return false
	}
	sourcePath := strings.Trim(strings.ToLower(sourceURL.Path), "/")
	indexPath := strings.Trim(strings.ToLower(indexURL.Path), "/")
	return sourcePath != "" && strings.HasPrefix(indexPath, sourcePath+"/")
}

// AddRepo validates a Git repository URL or index.json URL, performs an initial
// sync into cache.db, and stores the repository record.
func (s *Service) AddRepo(ctx context.Context, rawURL string) (*RepoRecord, error) {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid repository url")
	}

	if parsed.Path == "/index.json" || strings.HasSuffix(parsed.Path, "/index.json") {
		parsed.Fragment = ""
		return s.addIndexRepo(ctx, parsed.String(), trimmed)
	}

	gitURL, err := canonicalGitURL(trimmed)
	if err != nil {
		return nil, err
	}
	gitID := repositoryIDForGit(gitURL)
	if existing, err := s.getRecord(gitID); err == nil && existing != nil {
		return s.Get(gitID)
	}

	candidate := &RepoRecord{
		ID:        gitID,
		Kind:      RepoKindGit,
		SourceURL: gitURL,
		AddedAt:   time.Now(),
	}
	if err := s.syncGitRepoRecord(ctx, candidate); err == nil {
		if err := s.putRecord(candidate); err != nil {
			return nil, err
		}
		if s.logger != nil {
			s.logger.Info("Git repository stored", "repo_id", candidate.ID, "source_url", candidate.SourceURL)
		}
		return s.Get(candidate.ID)
	} else {
		s.purgeRepoCache(ctx, gitID)
		// Fall back to probing <url>/index.json for simple HTTP directory stores.
		fallbackIndexURL := strings.TrimRight(trimmed, "/") + "/index.json"
		if indexRec, indexErr := s.addIndexRepo(ctx, fallbackIndexURL, trimmed); indexErr == nil {
			return indexRec, nil
		}
		return nil, fmt.Errorf("no usable git repository or index: %w", err)
	}
}

func (s *Service) addIndexRepo(ctx context.Context, indexURL, sourceURL string) (*RepoRecord, error) {
	id := repositoryIDForIndex(indexURL)
	if existing, err := s.getRecord(id); err == nil && existing != nil {
		return s.Get(id)
	}
	stored := &RepoRecord{
		ID:        id,
		Kind:      RepoKindIndex,
		IndexURL:  indexURL,
		SourceURL: sourceURL,
		AddedAt:   time.Now(),
	}
	if err := s.syncIndexRepoRecord(ctx, stored); err != nil {
		s.purgeRepoCache(ctx, id)
		return nil, fmt.Errorf("no usable index: %w", err)
	}
	if err := s.putRecord(stored); err != nil {
		return nil, err
	}
	if s.logger != nil {
		s.logger.Info("Repository stored", "repo_id", id, "index_url", indexURL, "source_url", sourceURL)
	}
	return s.Get(id)
}

// EnsureBuiltinRepos seeds the code-defined repositories without network
// validation, so startup never depends on store availability.
func (s *Service) EnsureBuiltinRepos() error {
	for _, builtin := range BuiltinRepos {
		kind := builtin.Kind
		if kind == "" {
			kind = RepoKindGit
		}
		var id string
		if kind == RepoKindGit {
			id = repositoryIDForGit(builtin.Source)
		} else {
			id = repositoryIDForIndex(builtin.Index)
		}
		if existing, err := s.getRecord(id); err == nil && existing != nil {
			if !existing.Builtin || existing.Kind != kind || existing.IndexURL != builtin.Index || existing.SourceURL != builtin.Source {
				existing.Builtin = true
				existing.Kind = kind
				existing.IndexURL = builtin.Index
				existing.SourceURL = builtin.Source
				if err := s.putRecord(existing); err != nil {
					return err
				}
			}
			continue
		}
		seeded := &RepoRecord{
			ID:        id,
			Kind:      kind,
			IndexURL:  builtin.Index,
			SourceURL: builtin.Source,
			Builtin:   true,
			AddedAt:   time.Now(),
		}
		if err := s.putRecord(seeded); err != nil {
			return err
		}
		if s.logger != nil {
			s.logger.Info("Builtin repository seeded", "repo_id", id, "kind", kind, "source_url", builtin.Source)
		}
	}
	return nil
}

func normalizeRestoredRepo(repo *RepoRecord) (RepoRecord, error) {
	if repo == nil {
		return RepoRecord{}, fmt.Errorf("repository is required")
	}
	restored := *repo
	restored.Builtin = false
	if restored.Kind == "" {
		if strings.TrimSpace(restored.IndexURL) != "" {
			restored.Kind = RepoKindIndex
		} else {
			restored.Kind = RepoKindGit
		}
	}

	if restored.Kind == RepoKindGit {
		source := strings.TrimSpace(restored.SourceURL)
		if source == "" {
			return RepoRecord{}, fmt.Errorf("git repository source url is required")
		}
		if canonical, err := canonicalGitURL(source); err == nil {
			source = canonical
		}
		for _, builtin := range BuiltinRepos {
			if matchesBuiltinGitSource(source, builtin) {
				source = builtin.Source
				break
			}
		}
		restored.SourceURL = source
		restored.IndexURL = ""
		restored.ID = repositoryIDForGit(source)
	} else {
		indexURL := strings.TrimSpace(restored.IndexURL)
		if indexURL == "" {
			return RepoRecord{}, fmt.Errorf("repository index url is required")
		}
		restored.IndexURL = indexURL
		restored.ID = repositoryIDForIndex(indexURL)
		// Map legacy official store index backups to the built-in git store.
		for _, builtin := range BuiltinRepos {
			if matchesBuiltinGitSource(restored.SourceURL, builtin) || isOfficialStoreIndexURL(restored.IndexURL, builtin) {
				restored.ID = repositoryIDForGit(builtin.Source)
				restored.Kind = RepoKindGit
				restored.SourceURL = builtin.Source
				restored.IndexURL = ""
				break
			}
		}
	}
	return restored, nil
}

// SameIdentity reports whether two repository records identify the same store,
// ignoring trailing slashes, .git suffixes, query/fragment, and scheme/host case.
func SameIdentity(first, second *RepoRecord) bool {
	if first == nil || second == nil {
		return false
	}
	if first.ID != "" && first.ID == second.ID {
		return true
	}
	firstCanonical := CanonicalID(first)
	if firstCanonical != "" && firstCanonical == CanonicalID(second) {
		return true
	}
	if first.SourceURL != "" && second.SourceURL != "" && comparableRepoURL(first.SourceURL) == comparableRepoURL(second.SourceURL) {
		return true
	}
	return first.IndexURL != "" && second.IndexURL != "" && comparableRepoURL(first.IndexURL) == comparableRepoURL(second.IndexURL)
}

// CanonicalID returns the stored repository ID that Restore resolves repo to.
// When repo lacks enough fields to normalize, its existing ID is returned.
func CanonicalID(repo *RepoRecord) string {
	if repo == nil {
		return ""
	}
	normalized, err := normalizeRestoredRepo(repo)
	if err != nil {
		return repo.ID
	}
	return normalized.ID
}

// Restore stores a backup repository without fetching from the network.
func (s *Service) Restore(repo *RepoRecord) error {
	restored, err := normalizeRestoredRepo(repo)
	if err != nil {
		return err
	}

	existing, err := s.getRecord(restored.ID)
	if err == nil && existing != nil {
		return nil
	}
	if err != nil && !errors.Is(err, apierrors.ErrNotFound) {
		return err
	}
	if restored.AddedAt.IsZero() {
		restored.AddedAt = time.Now()
	}
	if err := s.putRecord(&restored); err != nil {
		return err
	}
	if s.logger != nil {
		s.logger.Info("Repository restored", "repo_id", restored.ID, "kind", restored.Kind)
	}
	return nil
}

// Remove deletes a repository record and its cached state.
func (s *Service) Remove(id string) error {
	if existing, err := s.getRecord(id); err == nil && existing != nil && existing.Builtin {
		if s.logger != nil {
			s.logger.Warn("Builtin repository removal blocked", "repo_id", id, "reason", "builtin_protected")
		}
		return fmt.Errorf("remove repo %q: %w", id, ErrBuiltinRepoProtected)
	}
	if err := s.deleteRecord(id); err != nil {
		return err
	}
	s.purgeRepoCache(context.Background(), id)
	s.invalidateLibraries(id)
	if s.logger != nil {
		s.logger.Info("Repository deleted", "repo_id", id)
	}
	return nil
}

// Sync fetches the latest repository state from its remote into cache.db.
// Concurrent callers for the same repository share one in-flight sync.
func (s *Service) Sync(ctx context.Context, id string) error {
	rec, err := s.getRecord(id)
	if err != nil {
		return err
	}
	return s.runSyncFlight(ctx, rec, true)
}

// SyncAll syncs every configured repository into cache.db and returns per-repo errors.
func (s *Service) SyncAll(ctx context.Context) map[string]error {
	records, err := s.listRecords()
	if err != nil {
		return map[string]error{"": err}
	}
	results := make(map[string]error, len(records))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, rec := range records {
		wg.Add(1)
		go func(rec *RepoRecord) {
			defer wg.Done()
			syncErr := s.Sync(ctx, rec.ID)
			mu.Lock()
			results[rec.ID] = syncErr
			mu.Unlock()
		}(rec)
	}
	wg.Wait()
	return results
}

func (s *Service) syncStateStatus(ctx context.Context, id string) (synced bool, needsReindex bool) {
	cache, err := s.requireCache()
	if err != nil {
		return false, false
	}
	state, err := query.First[record.PluginRepoSyncState](
		ctx, cache,
		clause.Eq{Column: "repo_id", Value: id},
	)
	if err != nil || state.SyncedAt == nil {
		return false, false
	}
	if state.IndexedRouterAPI == luaplugin.PluginAPIVersion.String() {
		return true, false
	}
	return false, true
}

func (s *Service) ensureSynced(ctx context.Context, rec *RepoRecord) error {
	if _, err := s.requireCache(); err != nil {
		return err
	}
	if synced, _ := s.syncStateStatus(ctx, rec.ID); synced {
		return nil
	}
	return s.runSyncFlight(ctx, rec, false)
}

func (s *Service) runSyncFlight(ctx context.Context, rec *RepoRecord, force bool) error {
	s.syncMu.Lock()
	if flight, active := s.syncFlights[rec.ID]; active {
		s.syncMu.Unlock()
		select {
		case <-flight.done:
			return flight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var needsReindex bool
	if !force {
		var synced bool
		synced, needsReindex = s.syncStateStatus(ctx, rec.ID)
		if synced {
			s.syncMu.Unlock()
			return nil
		}
	}
	flight := &syncFlight{done: make(chan struct{})}
	s.syncFlights[rec.ID] = flight
	timeout := s.syncTimeout
	if timeout <= 0 {
		timeout = gitSyncTimeout
	}
	s.syncMu.Unlock()

	copied := *rec
	go func() {
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		var err error
		if !force && needsReindex {
			err = s.reindexCachedRepo(syncCtx, &copied)
			if err != nil {
				err = s.syncAndPersist(syncCtx, &copied)
			}
		} else {
			err = s.syncAndPersist(syncCtx, &copied)
		}
		flight.err = err
		s.syncMu.Lock()
		delete(s.syncFlights, copied.ID)
		s.syncMu.Unlock()
		close(flight.done)
	}()

	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) syncAndPersist(ctx context.Context, rec *RepoRecord) error {
	var err error
	if rec.Kind == RepoKindGit {
		err = s.syncGitRepoRecord(ctx, rec)
	} else {
		err = s.syncIndexRepoRecord(ctx, rec)
	}
	if err != nil {
		s.recordSyncError(ctx, rec.ID, err)
		return err
	}
	return s.putRecord(rec)
}

func (s *Service) reindexCachedRepo(ctx context.Context, rec *RepoRecord) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	state, err := query.First[record.PluginRepoSyncState](
		ctx, cache,
		clause.Eq{Column: "repo_id", Value: rec.ID},
	)
	if err != nil || state.SyncedAt == nil {
		return fmt.Errorf("repository %q has no cached sync state", rec.ID)
	}
	routerAPI := luaplugin.PluginAPIVersion.String()
	if state.IndexedRouterAPI == routerAPI {
		return nil
	}
	var versions []record.PluginRepoVersion
	if rec.Kind == RepoKindGit {
		versions, err = reindexCachedGitRepository(ctx, cache, rec, s.describer, s.logger)
		if err != nil {
			return err
		}
	} else {
		versions, err = s.collectCachedIndexVersions(ctx, cache, rec, state)
		if err != nil {
			return err
		}
	}
	state.IndexedRouterAPI = routerAPI
	if err := cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if len(versions) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &versions, 200, clause.OnConflict{UpdateAll: true}); err != nil {
				return err
			}
		}
		return query.Create(ctx, transaction, &state, clause.OnConflict{UpdateAll: true})
	}); err != nil {
		return err
	}
	s.invalidateLibraries(rec.ID)
	return nil
}

func (s *Service) collectCachedIndexVersions(ctx context.Context, cache *gorm.DB, rec *RepoRecord, state record.PluginRepoSyncState) ([]record.PluginRepoVersion, error) {
	var idx repositoryIndex
	if err := json.Unmarshal(state.IndexJSON, &idx); err != nil {
		return nil, err
	}
	libraries := []luaplugin.Library{}
	for _, path := range libraryPaths(idx.Libraries) {
		blob, err := query.First[record.PluginRepoBlob](
			ctx, cache,
			clause.Eq{Column: "repo_id", Value: rec.ID},
			clause.Eq{Column: "path", Value: path},
		)
		if err != nil {
			return nil, err
		}
		libraries = append(libraries, luaplugin.Library{Source: blob.Source, Origin: idx.Title + ": " + path})
	}
	versions := []record.PluginRepoVersion{}
	for _, file := range buildRepoFilesFromIndex(&idx, rec) {
		blob, err := query.First[record.PluginRepoBlob](
			ctx, cache,
			clause.Eq{Column: "repo_id", Value: rec.ID},
			clause.Eq{Column: "path", Value: file.Path},
		)
		if err != nil {
			continue
		}
		versions = append(versions, buildIndexVersionRow(ctx, rec.ID, file.Path, blob.Source, blob.FetchedAt, libraries, s.describer, s.logger))
	}
	return versions, nil
}

func (s *Service) syncGitRepoRecord(ctx context.Context, rec *RepoRecord) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	routerAPI := luaplugin.PluginAPIVersion.String()
	previousHead := ""
	if prev, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: rec.ID}); err == nil && prev.IndexedRouterAPI == routerAPI {
		previousHead = prev.HeadCommit
	}
	res, err := syncGitRepository(ctx, cache, rec, previousHead, s.httpClientForGit(), s.describer, s.logger)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	state := record.PluginRepoSyncState{
		RepoID:           rec.ID,
		HeadCommit:       res.HeadCommit,
		DefaultBranch:    res.DefaultBranch,
		IndexedRouterAPI: routerAPI,
		SyncedAt:         &now,
		LastError:        "",
		IndexJSON:        res.IndexJSON,
		Readme:           res.Readme,
		License:          res.License,
	}
	if err := cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if res.Storer != nil {
			if err := res.Storer.Flush(ctx, transaction); err != nil {
				return err
			}
		}
		if len(res.Versions) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &res.Versions, 200, clause.OnConflict{UpdateAll: true}); err != nil {
				return err
			}
		}
		return query.Create(ctx, transaction, &state, clause.OnConflict{UpdateAll: true})
	}); err != nil {
		return err
	}
	s.invalidateLibraries(rec.ID)
	rec.Title = res.Index.Title
	rec.Description = res.Index.Description
	rec.SyncedAt = &now
	return nil
}

func (s *Service) syncIndexRepoRecord(ctx context.Context, rec *RepoRecord) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	ref := s.referenceOf(rec)
	files, idx, err := s.index.listWithIndex(ctx, ref)
	if err != nil {
		return err
	}
	indexJSON, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	libraries := []luaplugin.Library{}
	blobs := []record.PluginRepoBlob{}
	versions := []record.PluginRepoVersion{}
	for _, path := range libraryPaths(idx.Libraries) {
		source, err := s.index.FetchFile(ctx, ref, path)
		if err != nil {
			return fmt.Errorf("library %s: %w", path, err)
		}
		blobs = append(blobs, record.PluginRepoBlob{RepoID: rec.ID, Path: path, Source: source, FetchedAt: now})
		libraries = append(libraries, luaplugin.Library{Source: source, Origin: idx.Title + ": " + path})
	}
	for _, file := range files {
		source, err := s.index.download(ctx, file.URL, maxGitBlobBytes)
		if err != nil {
			continue
		}
		blobs = append(blobs, record.PluginRepoBlob{
			RepoID:    rec.ID,
			Path:      file.Path,
			Source:    source,
			FetchedAt: now,
		})
		versions = append(versions, buildIndexVersionRow(ctx, rec.ID, file.Path, source, now, libraries, s.describer, s.logger))
	}
	readme, _, _ := s.index.ReadMe(ctx, ref)
	license, _, _ := s.index.License(ctx, ref)
	state := record.PluginRepoSyncState{
		RepoID:           rec.ID,
		IndexedRouterAPI: luaplugin.PluginAPIVersion.String(),
		SyncedAt:         &now,
		LastError:        "",
		IndexJSON:        indexJSON,
		Readme:           readme,
		License:          license,
	}
	if err := cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if len(blobs) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &blobs, 200, clause.OnConflict{UpdateAll: true}); err != nil {
				return err
			}
		}
		if len(versions) > 0 {
			if err := query.CreateInBatches(ctx, transaction, &versions, 200, clause.OnConflict{UpdateAll: true}); err != nil {
				return err
			}
		}
		return query.Create(ctx, transaction, &state, clause.OnConflict{UpdateAll: true})
	}); err != nil {
		return err
	}
	s.invalidateLibraries(rec.ID)
	rec.Title = idx.Title
	rec.Description = idx.Description
	rec.SyncedAt = &now
	return nil
}

func buildIndexVersionRow(ctx context.Context, repoID, path string, source []byte, now time.Time, libraries []luaplugin.Library, describer DescribeFunc, logger *slog.Logger) record.PluginRepoVersion {
	row := record.PluginRepoVersion{
		RepoID:      repoID,
		Path:        path,
		CommitHash:  "",
		CommittedAt: now,
	}
	manifest, err := luaplugin.ParseManifest(source)
	if err != nil {
		row.ParseError = "manifest: " + err.Error()
		return row
	}
	row.PluginID = manifest.ID
	row.Version = manifest.Version
	row.PluginAPIVersion = manifest.API
	row.DisplayName = manifest.Name
	row.Author = manifest.Author()
	row.Description = manifest.Description
	if rawPerms, err := json.Marshal(manifest.Permissions(manifest.Libraries)); err == nil {
		row.PermissionsJSON = rawPerms
	}
	compatibility := luaplugin.Compatibility(manifest.API)
	subsystems := []string{}
	if compatibility.Compatible && describer != nil {
		if desc, err := describer(ctx, source, libraries); err == nil {
			if desc.Subsystems != nil {
				subsystems = desc.Subsystems
			}
			row.IconURL = desc.Icon
		} else if logger != nil {
			logger.Debug("Plugin description fails", "repository_id", repoID, "path", path, "error", err)
		}
	}
	if rawSubs, err := json.Marshal(subsystems); err == nil {
		row.SubsystemsJSON = rawSubs
	}
	return row
}

func (s *Service) recordSyncError(ctx context.Context, repoID string, syncErr error) {
	if s.cache == nil || syncErr == nil {
		return
	}
	existing, err := query.First[record.PluginRepoSyncState](ctx, s.cache, clause.Eq{Column: "repo_id", Value: repoID})
	if err != nil {
		existing = record.PluginRepoSyncState{RepoID: repoID}
	}
	existing.LastError = syncErr.Error()
	_ = query.Create(ctx, s.cache, &existing, clause.OnConflict{UpdateAll: true})
}

func (s *Service) purgeRepoCache(ctx context.Context, repoID string) {
	if s.cache == nil {
		return
	}
	cond := clause.Eq{Column: "repo_id", Value: repoID}
	_, _ = query.Delete[record.PluginRepoSyncState](ctx, s.cache, cond)
	_, _ = query.Delete[record.PluginRepoGitRef](ctx, s.cache, cond)
	_, _ = query.Delete[record.PluginRepoGitObject](ctx, s.cache, cond)
	_, _ = query.Delete[record.PluginRepoGitShallow](ctx, s.cache, cond)
	_, _ = query.Delete[record.PluginRepoVersion](ctx, s.cache, cond)
	_, _ = query.Delete[record.PluginRepoBlob](ctx, s.cache, cond)
}

// ClearCache removes every cached repository index, Git object, version,
// and blob from cache.db. Repository records themselves stay intact.
func (s *Service) ClearCache(ctx context.Context) error {
	s.invalidateAllLibraries()
	if s.cache == nil {
		return nil
	}
	return s.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		everything := transaction.Session(&gorm.Session{AllowGlobalUpdate: true})
		for _, model := range []any{
			&record.PluginRepoSyncState{},
			&record.PluginRepoGitRef{},
			&record.PluginRepoGitObject{},
			&record.PluginRepoGitShallow{},
			&record.PluginRepoVersion{},
			&record.PluginRepoBlob{},
		} {
			if err := everything.Delete(model).Error; err != nil {
				return db.Translate(err)
			}
		}
		return nil
	})
}

// GetIndex returns the cached index document with display info and files.
func (s *Service) GetIndex(ctx context.Context, id string) (IndexDoc, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return IndexDoc{}, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return IndexDoc{}, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return IndexDoc{}, err
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: id})
	if err != nil {
		return IndexDoc{}, err
	}
	var idx repositoryIndex
	if err := json.Unmarshal(state.IndexJSON, &idx); err != nil {
		return IndexDoc{}, fmt.Errorf("decode cached index: %w", err)
	}
	files := buildRepoFilesFromIndex(&idx, rec)
	return IndexDoc{Title: idx.Title, Description: idx.Description, Files: files}, nil
}

func buildRepoFilesFromIndex(idx *repositoryIndex, rec *RepoRecord) []RepoFile {
	output := make([]RepoFile, 0, len(idx.Plugins))
	seen := map[string]bool{}
	directory := ""
	if rec.Kind == RepoKindIndex {
		directory = indexDirectory(rec.IndexURL)
	}
	for _, name := range idx.Plugins {
		name = strings.TrimSpace(name)
		if name == "" || !strings.HasSuffix(name, ".lua") || strings.Contains(name, "/") {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		file := RepoFile{Path: "llm-router-plugins/" + name}
		if directory != "" {
			file.URL = directory + "/" + name
		}
		output = append(output, file)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Path < output[j].Path })
	return output
}

// Libraries returns every library file a repository publishes.
func (s *Service) Libraries(ctx context.Context, id string) ([]luaplugin.Library, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return nil, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return nil, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return nil, err
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: id})
	if err != nil {
		return nil, db.Translate(err)
	}
	if state.SyncedAt != nil {
		s.libMu.RLock()
		cached, hit := s.libCache[id]
		s.libMu.RUnlock()
		if hit && cached.headCommit == state.HeadCommit && cached.syncedAt.Equal(*state.SyncedAt) {
			return append([]luaplugin.Library{}, cached.libraries...), nil
		}
	}
	var index repositoryIndex
	if err := json.Unmarshal(state.IndexJSON, &index); err != nil {
		return nil, fmt.Errorf("decode cached index: %w", err)
	}
	libraries := []luaplugin.Library{}
	for _, path := range libraryPaths(index.Libraries) {
		source, err := s.FetchFile(ctx, id, path)
		if err != nil {
			return nil, fmt.Errorf("library %s: %w", path, err)
		}
		libraries = append(libraries, luaplugin.Library{Source: source, Origin: rec.Title + ": " + path})
	}
	if state.SyncedAt != nil {
		s.libMu.Lock()
		s.libCache[id] = cachedRepoLibraries{
			headCommit: state.HeadCommit,
			syncedAt:   *state.SyncedAt,
			libraries:  append([]luaplugin.Library{}, libraries...),
		}
		s.libMu.Unlock()
	}
	return libraries, nil
}

// ResolveLibrary finds the newest compatible library version in the plugin's
// repository that satisfies a range. For Git repositories it considers both
// HEAD and the plugin commit's tree so historical compatible commits keep
// resolving dependencies after HEAD moves to a newer plugin API.
func (s *Service) ResolveLibrary(ctx context.Context, origin luaplugin.PluginOrigin, id string, versionRange luaplugin.VersionRange) (luaplugin.Library, error) {
	if origin.RepoID == "" {
		return luaplugin.Library{}, fmt.Errorf("a manual install brings its libraries with it")
	}
	libraries, headErr := s.Libraries(ctx, origin.RepoID)
	if origin.Commit != "" {
		if rec, err := s.getRecord(origin.RepoID); err == nil && rec.Kind == RepoKindGit {
			if cache, cacheErr := s.requireCache(); cacheErr == nil {
				if commitLibraries, treeErr := readGitTreeLibraries(ctx, cache, origin.RepoID, origin.Commit, rec.Title); treeErr == nil {
					libraries = append(libraries, commitLibraries...)
				}
			}
		}
	}
	if len(libraries) == 0 && headErr != nil {
		return luaplugin.Library{}, headErr
	}
	return BestLibrary(libraries, id, versionRange)
}

// libraryPaths maps the library names of an index to repository paths and
// drops invalid names.
func libraryPaths(names []string) []string {
	paths := []string{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "/") || !strings.HasSuffix(name, ".lua") {
			continue
		}
		paths = append(paths, libraryDirectory+name)
	}
	return paths
}

// CachedLibraries reads the libraries of every synced repository from the
// cache file alone. It never syncs or downloads, so it works offline and on
// a read-only handle. A library the cache does not hold is left out.
func CachedLibraries(ctx context.Context, cache *gorm.DB) ([]luaplugin.Library, error) {
	states, err := query.Find[record.PluginRepoSyncState](ctx, cache)
	if err != nil {
		return nil, db.Translate(err)
	}
	libraries := []luaplugin.Library{}
	for _, state := range states {
		if len(state.IndexJSON) == 0 {
			continue
		}
		var index repositoryIndex
		if err := json.Unmarshal(state.IndexJSON, &index); err != nil {
			return nil, fmt.Errorf("decode cached index of %s: %w", state.RepoID, err)
		}
		for _, path := range libraryPaths(index.Libraries) {
			source, err := readGitBlob(ctx, cache, state.RepoID, path, "")
			if err != nil {
				blob, blobErr := query.First[record.PluginRepoBlob](
					ctx, cache,
					clause.Eq{Column: "repo_id", Value: state.RepoID},
					clause.Eq{Column: "path", Value: path},
				)
				if blobErr != nil {
					continue
				}
				source = blob.Source
			}
			libraries = append(libraries, luaplugin.Library{Source: source, Origin: index.Title + ": " + path})
		}
	}
	return libraries, nil
}

// BestLibrary picks the newest version of a library that satisfies a range.
func BestLibrary(libraries []luaplugin.Library, id string, versionRange luaplugin.VersionRange) (luaplugin.Library, error) {
	var best *luaplugin.Library
	var bestVersion luaplugin.SemVer
	found := []string{}
	for index := range libraries {
		manifest, err := luaplugin.ParseLibraryManifest(id, libraries[index].Source)
		if err != nil || manifest.ID != id {
			continue
		}
		version, err := luaplugin.ParseSemVer(manifest.Version)
		if err != nil {
			continue
		}
		found = append(found, version.String())
		if versionRange.Contains(version) && (best == nil || version.Compare(bestVersion) > 0) {
			library := libraries[index]
			library.ID, library.Version = id, version.String()
			best, bestVersion = &library, version
		}
	}
	if best == nil {
		return luaplugin.Library{}, fmt.Errorf("no version satisfies the range, found %v", found)
	}
	return *best, nil
}

// ListPluginFiles lists plugin files for one repository from cache.db.
func (s *Service) ListPluginFiles(ctx context.Context, id string) ([]RepoFile, error) {
	doc, err := s.GetIndex(ctx, id)
	if err != nil {
		return nil, err
	}
	return doc.Files, nil
}

// ListCachedVersions returns cached version entries for one plugin path in a repo,
// ordered newest first. Multiple commits declaring the same version collapse to
// the newest commit for that version.
func (s *Service) ListCachedVersions(ctx context.Context, id, path string) ([]RepoVersion, bool, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return nil, false, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return nil, rec.Kind == RepoKindGit, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return nil, rec.Kind == RepoKindGit, err
	}
	rows, err := query.Find[record.PluginRepoVersion](
		ctx, cache,
		clause.Eq{Column: "repo_id", Value: id},
		clause.Eq{Column: "path", Value: path},
		clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "committed_at"}, Desc: true}}},
	)
	if err != nil {
		return nil, rec.Kind == RepoKindGit, err
	}
	out := make([]RepoVersion, 0, len(rows))
	for _, row := range rows {
		out = append(out, toRepoVersion(row))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CommittedAt.Equal(out[j].CommittedAt) {
			return out[i].CommittedAt.After(out[j].CommittedAt)
		}
		if out[i].Version != "" && out[j].Version != "" && out[i].Version != out[j].Version {
			if cmp, err := luaplugin.CompareVersions(out[i].Version, out[j].Version); err == nil && cmp != 0 {
				return cmp > 0
			}
		}
		return out[i].CommitHash > out[j].CommitHash
	})
	return deduplicateRepoVersions(out), rec.Kind == RepoKindGit, nil
}

// LatestCompatible picks the newest cached version at path that matches this
// router's plugin API and resolves its library dependencies. Newer commits for
// future router APIs or unparseable formats are skipped so older routers keep
// installing and updating cleanly. When no version is compatible, a structured
// incompatibility entry is preferred over a raw parse error.
func (s *Service) LatestCompatible(
	ctx context.Context,
	repoID, path string,
	resolvePermissions func(context.Context, luaplugin.PluginOrigin, luaplugin.Permissions) (luaplugin.Permissions, error),
) (RepoVersion, error) {
	applyResolve := func(version RepoVersion) RepoVersion {
		if resolvePermissions == nil || version.Permissions == nil {
			return version
		}
		origin := luaplugin.PluginOrigin{RepoID: version.RepoID, Path: version.Path, Commit: version.CommitHash}
		resolved, err := resolvePermissions(ctx, origin, *version.Permissions)
		if err != nil {
			version.Permissions, version.Error = nil, err.Error()
			return version
		}
		version.Permissions = &resolved
		return version
	}
	versions, _, err := s.ListCachedVersions(ctx, repoID, path)
	if err != nil {
		return RepoVersion{}, err
	}
	if len(versions) == 0 {
		return applyResolve(s.Head(ctx, repoID, path)), nil
	}
	var incompatibleFallback *RepoVersion
	var resolveFailure *RepoVersion
	for index := range versions {
		candidate := versions[index]
		if candidate.Error != "" {
			continue
		}
		if candidate.Compatibility == nil || !candidate.Compatibility.Compatible {
			if incompatibleFallback == nil && candidate.Compatibility != nil {
				copied := candidate
				incompatibleFallback = &copied
			}
			continue
		}
		resolved := applyResolve(candidate)
		if resolved.Error == "" && resolved.Permissions != nil {
			return resolved, nil
		}
		if resolveFailure == nil {
			copied := resolved
			resolveFailure = &copied
		}
	}
	if resolveFailure != nil {
		return *resolveFailure, nil
	}
	if incompatibleFallback != nil {
		return *incompatibleFallback, nil
	}
	return versions[0], nil
}

// deduplicateRepoVersions keeps only the newest commit per declared version so
// repeated edits that do not bump the manifest version do not appear as
// duplicate entries. Rows without a version (such as manifest parse errors) are
// preserved untouched.
func deduplicateRepoVersions(versions []RepoVersion) []RepoVersion {
	if len(versions) <= 1 {
		return versions
	}
	seen := make(map[string]struct{}, len(versions))
	deduplicated := make([]RepoVersion, 0, len(versions))
	for _, version := range versions {
		key := versionDeduplicationKey(version.Version)
		if key != "" {
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
		}
		deduplicated = append(deduplicated, version)
	}
	return deduplicated
}

func versionDeduplicationKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if parsed, err := luaplugin.ParseSemVer(trimmed); err == nil {
		return parsed.String()
	}
	return trimmed
}

// Head describes the plugin at the HEAD of a repository. A repository that
// was never read syncs first. A plugin that cannot be read reports why in
// Error.
func (s *Service) Head(ctx context.Context, id, path string) RepoVersion {
	if cached, ok := s.cachedHead(ctx, id, path); ok {
		return *cached
	}
	source, err := s.FetchFile(ctx, id, path)
	if err != nil {
		return RepoVersion{RepoID: id, Path: path, Subsystems: []string{}, Error: err.Error()}
	}
	if cached, ok := s.cachedHead(ctx, id, path); ok {
		return *cached
	}
	libraries, err := s.Libraries(ctx, id)
	if err != nil {
		return RepoVersion{RepoID: id, Path: path, Subsystems: []string{}, Error: err.Error()}
	}
	return toRepoVersion(buildIndexVersionRow(ctx, id, path, source, time.Now().UTC(), libraries, s.describer, s.logger))
}

// cachedHead returns the cached HEAD version entry for (id, path) when available.
func (s *Service) cachedHead(ctx context.Context, id, path string) (*RepoVersion, bool) {
	cache, err := s.requireCache()
	if err != nil {
		return nil, false
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: id})
	if err != nil || state.SyncedAt == nil {
		return nil, false
	}
	if state.HeadCommit != "" {
		rows, err := query.Find[record.PluginRepoVersion](
			ctx, cache,
			clause.Eq{Column: "repo_id", Value: id},
			clause.Eq{Column: "path", Value: path},
			clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "committed_at"}, Desc: true}}},
		)
		if err == nil && len(rows) > 0 {
			ver := toRepoVersion(rows[0])
			return &ver, true
		}
		return nil, false
	}
	row, err := query.First[record.PluginRepoVersion](
		ctx, cache,
		clause.Eq{Column: "repo_id", Value: id},
		clause.Eq{Column: "path", Value: path},
		clause.Eq{Column: "commit_hash", Value: ""},
	)
	if err != nil {
		return nil, false
	}
	ver := toRepoVersion(row)
	return &ver, true
}

func toRepoVersion(row record.PluginRepoVersion) RepoVersion {
	ver := RepoVersion{
		RepoID:           row.RepoID,
		Path:             row.Path,
		CommitHash:       row.CommitHash,
		PluginID:         row.PluginID,
		Version:          row.Version,
		PluginAPIVersion: row.PluginAPIVersion,
		DisplayName:      row.DisplayName,
		Author:           row.Author,
		Description:      row.Description,
		Subsystems:       []string{},
		IconURL:          row.IconURL,
		CommittedAt:      row.CommittedAt,
		CommitMessage:    row.CommitMessage,
		Error:            row.ParseError,
	}
	if len(row.PermissionsJSON) > 0 {
		var perms luaplugin.Permissions
		if err := json.Unmarshal(row.PermissionsJSON, &perms); err == nil {
			ver.Permissions = &perms
		}
	}
	if len(row.SubsystemsJSON) > 0 {
		var subs []string
		if err := json.Unmarshal(row.SubsystemsJSON, &subs); err == nil && subs != nil {
			ver.Subsystems = subs
		}
	}
	if row.Version != "" && row.PluginAPIVersion != "" {
		compat := luaplugin.Compatibility(row.PluginAPIVersion)
		ver.Compatibility = &compat
	}
	return ver
}

// FetchFile reads one plugin file at the repository's HEAD from cache.db.
func (s *Service) FetchFile(ctx context.Context, id, path string) ([]byte, error) {
	return s.FetchFileAtCommit(ctx, id, path, "")
}

// FetchFileAtCommit reads one plugin file at a specific Git commit (or HEAD when
// commit is empty) from cache.db.
func (s *Service) FetchFileAtCommit(ctx context.Context, id, path, commit string) ([]byte, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return nil, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return nil, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return nil, err
	}
	if rec.Kind == RepoKindGit {
		// Support both llm-router-plugins/<name> and root <name> in git repos.
		source, err := readGitBlob(ctx, cache, id, path, commit)
		if err == nil {
			return source, nil
		}
		if strings.HasPrefix(path, "llm-router-plugins/") {
			rootPath := strings.TrimPrefix(path, "llm-router-plugins/")
			if rootSource, rootErr := readGitBlob(ctx, cache, id, rootPath, commit); rootErr == nil {
				return rootSource, nil
			}
		}
		return nil, err
	}

	if commit != "" {
		return nil, fmt.Errorf("version rollback is not supported for index repositories")
	}
	blob, err := query.First[record.PluginRepoBlob](
		ctx, cache,
		clause.Eq{Column: "repo_id", Value: id},
		clause.Eq{Column: "path", Value: path},
	)
	if err == nil {
		return blob.Source, nil
	}
	return s.index.FetchFile(ctx, s.referenceOf(rec), path)
}

// ReadMe returns the repository README when present.
func (s *Service) ReadMe(ctx context.Context, id string) (string, bool, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return "", false, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return "", false, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return "", false, err
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: id})
	if err != nil {
		return "", false, err
	}
	return state.Readme, state.Readme != "", nil
}

// License returns the repository license when present.
func (s *Service) License(ctx context.Context, id string) (string, bool, error) {
	rec, err := s.getRecord(id)
	if err != nil {
		return "", false, err
	}
	if err := s.ensureSynced(ctx, rec); err != nil {
		return "", false, err
	}
	cache, err := s.requireCache()
	if err != nil {
		return "", false, err
	}
	state, err := query.First[record.PluginRepoSyncState](ctx, cache, clause.Eq{Column: "repo_id", Value: id})
	if err != nil {
		return "", false, err
	}
	return state.License, state.License != "", nil
}

func slugURL(value string) string {
	value = strings.ToLower(value)
	var builder strings.Builder
	prevDash := false
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			builder.WriteRune('-')
			prevDash = true
		}
	}
	output := strings.Trim(builder.String(), "-")
	if len(output) > 64 {
		output = output[:64]
	}
	if output == "" {
		output = "index"
	}
	return output
}

// ─────────────────────────────────────────────
// Index provider (index.json listing bare file names)
// ─────────────────────────────────────────────

var errRawNotFound = errors.New("raw file not found")

// repositoryIndex is index.json: repository display info and plugin file names.
// Versions and descriptions come from manifests at runtime.
type repositoryIndex struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Plugins     []string `json:"plugins"`
	// Libraries lists library file names of llm-router-libraries/, one per
	// version, such as "bridge-client@1.3.0.lua".
	Libraries []string `json:"libraries"`
}

// libraryDirectory holds the shared libraries of a repository.
const libraryDirectory = "llm-router-libraries/"

func (p *indexProvider) download(ctx context.Context, url string, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	response, err := p.httpClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		if p != nil && p.logger != nil {
			p.logger.Debug("Download returned not found", "index_url", url, "reason", "not_found")
		}
		return nil, errRawNotFound
	}
	if response.StatusCode != http.StatusOK {
		downloadErr := fmt.Errorf("download %q: status %d", url, response.StatusCode)
		if p != nil && p.logger != nil {
			p.logger.Warn("Download returned unexpected status", "index_url", url, "reason", "unexpected_status", "error", downloadErr)
		}
		return nil, downloadErr
	}
	return io.ReadAll(io.LimitReader(response.Body, limit))
}

func (p *indexProvider) fetchIndex(ctx context.Context, indexURL string) (*repositoryIndex, error) {
	body, err := p.download(ctx, indexURL, 64<<10)
	if err != nil {
		return nil, err
	}
	var index repositoryIndex
	if err := json.Unmarshal(body, &index); err != nil {
		return nil, fmt.Errorf("decode index: %w", err)
	}
	if len(index.Plugins) == 0 {
		return nil, fmt.Errorf("index lists no plugins")
	}
	return &index, nil
}

// indexDirectory returns the directory holding index.json.
func indexDirectory(indexURL string) string {
	return strings.TrimSuffix(indexURL, "/index.json")
}

func (p *indexProvider) listWithIndex(ctx context.Context, repositoryRef RepoRef) ([]RepoFile, *repositoryIndex, error) {
	index, err := p.fetchIndex(ctx, repositoryRef.IndexURL)
	if err != nil {
		return nil, nil, err
	}
	directory := indexDirectory(repositoryRef.IndexURL)
	output := []RepoFile{}
	seen := map[string]bool{}
	for _, name := range index.Plugins {
		name = strings.TrimSpace(name)
		if name == "" || !strings.HasSuffix(name, ".lua") || strings.Contains(name, "/") {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		output = append(output, RepoFile{Path: "llm-router-plugins/" + name, URL: directory + "/" + name})
	}
	sort.Slice(output, func(i, j int) bool { return output[i].Path < output[j].Path })
	return output, index, nil
}

func (p *indexProvider) FetchFile(ctx context.Context, repositoryRef RepoRef, path string) ([]byte, error) {
	if strings.HasPrefix(path, libraryDirectory) {
		name := strings.TrimPrefix(path, libraryDirectory)
		if name == "" || strings.Contains(name, "/") || !strings.HasSuffix(name, ".lua") {
			return nil, fmt.Errorf("invalid library path %q", path)
		}
		body, err := p.download(ctx, strings.TrimSuffix(indexDirectory(repositoryRef.IndexURL), "llm-router-plugins")+libraryDirectory+name, 1<<20)
		if err != nil {
			if errors.Is(err, errRawNotFound) {
				return nil, fmt.Errorf("library %q not found", path)
			}
			return nil, err
		}
		return body, nil
	}
	if !strings.HasPrefix(path, "llm-router-plugins/") || strings.Contains(strings.TrimPrefix(path, "llm-router-plugins/"), "/") {
		return nil, fmt.Errorf("invalid plugin path %q", path)
	}
	files, _, err := p.listWithIndex(ctx, repositoryRef)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Path == path {
			body, err := p.download(ctx, file.URL, 1<<20)
			if err != nil {
				if errors.Is(err, errRawNotFound) {
					return nil, fmt.Errorf("plugin %q not found", path)
				}
				return nil, err
			}
			return body, nil
		}
	}
	return nil, fmt.Errorf("plugin %q not in index", path)
}

func (p *indexProvider) fetchText(ctx context.Context, url string) (string, bool) {
	body, err := p.download(ctx, url, 256<<10)
	if err != nil {
		return "", false
	}
	return string(body), true
}

func (p *indexProvider) documentCandidates(ctx context.Context, repositoryRef RepoRef, names []string) (string, bool) {
	directory := indexDirectory(repositoryRef.IndexURL)
	parent := directory
	if i := strings.LastIndex(directory, "/"); i > 0 {
		parent = directory[:i]
	}
	directories := []string{directory}
	if parent != directory {
		directories = append(directories, parent)
	}
	for _, candidateDirectory := range directories {
		for _, name := range names {
			if content, ok := p.fetchText(ctx, candidateDirectory+"/"+name); ok {
				return content, true
			}
		}
	}
	return "", false
}

func (p *indexProvider) ReadMe(ctx context.Context, repositoryRef RepoRef) (string, bool, error) {
	content, ok := p.documentCandidates(ctx, repositoryRef, []string{"README.md"})
	return content, ok, nil
}

func (p *indexProvider) License(ctx context.Context, repositoryRef RepoRef) (string, bool, error) {
	content, ok := p.documentCandidates(ctx, repositoryRef, []string{"LICENSE.md", "LICENSE", "LICENSE.txt"})
	return content, ok, nil
}
