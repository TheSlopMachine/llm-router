// GORM-backed maintenance scheduling.
//
// GormService runs background jobs for provider plugins against
// context-taking dependencies. It owns no tables: jobs stay in-memory (the
// lastRun/running maps). Auth flow state has no table: expiry is enforced
// by the dashboard readers. Expired dashboard sessions are removed hourly
// through the wired session cleanup.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

const defaultCheckInterval = 60 * time.Second

// maxJobWorkers bounds concurrent job runs: jobs are independent per
// provider, but an unbounded fan-out would storm one upstream when many
// schedules align.
const maxJobWorkers = 4

// PluginJobs is the luaplugin surface the maintenance path needs: job
// schedules plus one job execution. The luaplugin Service satisfies it; the
// registry and RunJob signatures are storage-agnostic, so no luaplugin
// statement runs here.
type PluginJobs interface {
	Jobs(typeKey string) map[string]luaplugin.JobDescriptor
	RunJob(ctx context.Context, typeKey, jobName, reason, providerID string, providerConfig map[string]any) error
}

// ProviderInventory is the provider surface the maintenance path needs:
// one row for manual triggers plus the full list for ticks. Signatures
// match the provider GORM service.
type ProviderInventory interface {
	Get(ctx context.Context, identifier string) (*models.ProviderInstance, error)
	List(ctx context.Context) ([]*models.ProviderInstance, error)
}

// VirtualSyncer rebuilds managed virtual models from the warmed model
// cache after an automatic sync. The virtual GORM service satisfies it;
// sync failures log and continue like every other maintenance outcome.
type VirtualSyncer interface {
	SyncProviderModels(ctx context.Context, providerID string) ([]virtual.ProviderVMGroup, error)
}

// Compile-time proof that the GORM-backed provider service and the
// luaplugin service plug into the narrow maintenance interfaces without
// involving their package internals.
var (
	_ PluginJobs        = (*luaplugin.Service)(nil)
	_ ProviderInventory = (*provider.GormService)(nil)
	_ VirtualSyncer     = (*virtual.GormService)(nil)
)

// GormService runs background jobs for provider plugins against
// GORM-compatible dependencies. Scheduling semantics: bounded workers,
// overlap skips, startup bypass, auto-sync gate.
type GormService struct {
	jobBackend     PluginJobs
	providerSource ProviderInventory
	interval       time.Duration
	logger         *slog.Logger

	modelCatalog ModelCatalog
	modelProber  ModelProber

	virtualSyncer VirtualSyncer

	// sessionCleanup removes expired dashboard sessions; it runs at most
	// once per sessionCleanupInterval (nil = disabled).
	sessionCleanup     func(ctx context.Context) error
	lastSessionCleanup time.Time

	// cacheCleanup removes expired TTL cache rows such as dialogue sessions
	// (nil = disabled).
	cacheCleanup     func(ctx context.Context) error
	lastCacheCleanup time.Time

	pluginAutoUpdateEnabled      func(ctx context.Context) (bool, error)
	pluginAutoUpdateRepositories PluginAutoUpdateSource
	pluginAutoUpdatePlugins      PluginAutoUpdateStore
	lastPluginAutoUpdate         time.Time
	pluginAutoUpdateRunning      bool

	mutex       sync.Mutex
	lastRun     map[string]time.Time
	running     map[string]bool
	importLocks map[string]*sync.Mutex
	// modelChecks holds the start time of the last check of each model id
	// that a client request failed on.
	modelChecks map[string]time.Time
	// rechecking tracks model keys (providerID + "\x00" + modelName) currently
	// running a scheduled re-check so two passes never probe the same model.
	rechecking map[string]bool
}

// sessionCleanupInterval spaces expired-session removal: sessions expire in
// hours, so an hourly pass keeps the table bounded without per-tick writes.
const sessionCleanupInterval = time.Hour

// cacheCleanupInterval spaces expired TTL cache pruning so short-lived
// dialogue session hashes stay bounded.
const cacheCleanupInterval = 5 * time.Minute

// SetSessionCleanup wires expired-session removal into the tick.
func (s *GormService) SetSessionCleanup(cleanup func(ctx context.Context) error) {
	s.sessionCleanup = cleanup
}

// SetCacheCleanup wires expired cache pruning into startup and periodic ticks.
func (s *GormService) SetCacheCleanup(cleanup func(ctx context.Context) error) {
	s.cacheCleanup = cleanup
}

// NewGormService constructs a GORM-backed maintenance service with the
// default check interval. Construction performs no I/O. SetModelInfoService
// wires model sync and import.
func NewGormService(jobBackend PluginJobs, providerSource ProviderInventory, logger *slog.Logger) *GormService {
	return &GormService{
		jobBackend:     jobBackend,
		providerSource: providerSource,
		interval:       defaultCheckInterval,
		logger:         logger,
		lastRun:        map[string]time.Time{},
		running:        map[string]bool{},
		importLocks:    map[string]*sync.Mutex{},
		modelChecks:    map[string]time.Time{},
		rechecking:     map[string]bool{},
	}
}

// SetModelInfoService wires model sync for providers with
// config.models_auto_sync enabled, and manual model imports.
func (s *GormService) SetModelInfoService(catalog ModelCatalog) {
	s.modelCatalog = catalog
}

// SetVirtualSyncer wires managed virtual model rebuilds after a successful
// automatic model sync. A nil syncer skips the rebuild.
func (s *GormService) SetVirtualSyncer(syncer VirtualSyncer) {
	s.virtualSyncer = syncer
}

// WithInterval overrides the check interval (useful for testing).
func (s *GormService) WithInterval(duration time.Duration) *GormService {
	s.interval = duration
	return s
}

// RunStartupRefresh runs startup jobs synchronously. It never fails
// startup: every outcome logs inside the pass, and cancellation only stops
// launching new workers.
func (s *GormService) RunStartupRefresh(ctx context.Context) {
	s.cleanupCache(ctx, time.Now())
	s.runStartupJobs(ctx)
}

// Start launches the maintenance loop in a background goroutine.
// It stops when ctx is cancelled.
func (s *GormService) Start(ctx context.Context) {
	s.logInfo("Maintenance service started", "interval", s.interval)
	go func() {
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				s.logInfo("Maintenance service stopped")
				return
			case <-ticker.C:
				s.runCycle(ctx)
			}
		}
	}()
}

// RunJob triggers one job for one provider on demand (dashboard).
// Unknown jobs fail loudly; running jobs report busy.
func (s *GormService) RunJob(ctx context.Context, providerID, jobName string) error {
	instance, err := s.providerSource.Get(ctx, providerID)
	if err != nil {
		return err
	}
	jobs := s.jobBackend.Jobs(instance.TypeKey)
	if _, ok := jobs[jobName]; !ok {
		return fmt.Errorf("job %q not found for provider %q", jobName, providerID)
	}
	return s.launch(ctx, instance, jobName, "manual")
}

// runCycle runs due jobs, syncs opted-in model lists, then removes expired
// sessions when due. A provider-list failure never skips the other steps:
// they are independent and share only the tick.
func (s *GormService) runCycle(ctx context.Context) {
	s.runDueJobs(ctx, false)
	s.syncProviderModels(ctx)
	s.runDueModelRechecks(ctx)
	now := time.Now()
	s.cleanupCache(ctx, now)
	s.cleanupSessions(ctx, now)
	s.pruneModelChecks(now)
	s.runPluginAutoUpdate(ctx, now)
}

// cleanupCache runs the cache cleanup once per interval. The loop goroutine
// and startup call are its only callers, so lastCacheCleanup needs no lock.
func (s *GormService) cleanupCache(ctx context.Context, now time.Time) {
	if s.cacheCleanup == nil || (!s.lastCacheCleanup.IsZero() && now.Sub(s.lastCacheCleanup) < cacheCleanupInterval) {
		return
	}
	s.lastCacheCleanup = now
	if err := s.cacheCleanup(ctx); err != nil {
		s.logError("Expired cache cleanup fails", "operation", "cache_cleanup", "error", err)
		return
	}
	s.logDebug("Expired cache cleanup completes", "operation", "cache_cleanup")
}

// cleanupSessions runs the session cleanup once per interval. The loop
// goroutine is its only caller, so lastSessionCleanup needs no lock.
func (s *GormService) cleanupSessions(ctx context.Context, now time.Time) {
	if s.sessionCleanup == nil || now.Sub(s.lastSessionCleanup) < sessionCleanupInterval {
		return
	}
	s.lastSessionCleanup = now
	if err := s.sessionCleanup(ctx); err != nil {
		s.logError("Expired session cleanup fails", "operation", "session_cleanup", "error", err)
		return
	}
	s.logDebug("Expired session cleanup completes", "operation", "session_cleanup")
}

// runStartupJobs runs every job flagged run_on_startup once.
func (s *GormService) runStartupJobs(ctx context.Context) {
	s.runDueJobs(ctx, true)
}

// runDueJobs launches due jobs through a bounded worker pool. Workers are
// independent: one job's failure never affects the others. Overlap skips:
// a job already running keeps its slot and the tick passes it by.
// Cancellation stops launching new workers; in-flight workers run to
// completion so no job is abandoned mid-write.
func (s *GormService) runDueJobs(ctx context.Context, startup bool) {
	if s.providerSource == nil || s.jobBackend == nil {
		s.logDebug("Maintenance dependencies missing, skipping run")
		return
	}
	providers, err := s.providerSource.List(ctx)
	if err != nil {
		s.logError("Maintenance list providers fails", "error", err)
		return
	}
	type work struct {
		instance *models.ProviderInstance
		jobName  string
	}
	var queue []work
	for _, providerInstance := range providers {
		if providerInstance == nil {
			s.logDebug("Maintenance provider missing, skipping jobs")
			continue
		}
		if providerInstance.Disabled {
			s.logDebug("Maintenance provider disabled, skipping jobs", "provider_id", providerInstance.ID, "type", providerInstance.TypeKey)
			continue
		}
		jobs := s.jobBackend.Jobs(providerInstance.TypeKey)
		names := make([]string, 0, len(jobs))
		for name := range jobs {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			jobSpecification := jobs[name]
			if startup {
				if !jobSpecification.OnStart {
					s.logDebug("Maintenance job not flagged for startup, skipping", "provider_id", providerInstance.ID, "type", providerInstance.TypeKey, "job", name)
					continue
				}
			} else if !s.due(providerInstance.ID, name, jobSpecification.Every) {
				s.logDebug("Maintenance job not due, skipping", "provider_id", providerInstance.ID, "type", providerInstance.TypeKey, "job", name)
				continue
			}
			if !s.claim(providerInstance.ID, name) {
				s.logDebug("Maintenance job already running, skipping", "provider_id", providerInstance.ID, "type", providerInstance.TypeKey, "job", name)
				continue
			}
			queue = append(queue, work{instance: providerInstance, jobName: name})
		}
	}
	if len(queue) == 0 {
		s.logDebug("Maintenance tick completed without work", "startup", startup)
		return
	}
	var waitGroup sync.WaitGroup
	semaphore := make(chan struct{}, maxJobWorkers)
loop:
	for index, task := range queue {
		select {
		case <-ctx.Done():
			s.logDebug("Maintenance context cancelled, stopping launch", "provider_id", task.instance.ID, "type", task.instance.TypeKey, "job", task.jobName, "error", ctx.Err())
			for _, unstarted := range queue[index:] {
				s.release(unstarted.instance.ID, unstarted.jobName)
			}
			break loop
		case semaphore <- struct{}{}:
		}
		waitGroup.Add(1)
		go func(task work) {
			defer waitGroup.Done()
			defer func() { <-semaphore }()
			defer s.release(task.instance.ID, task.jobName)
			s.runOne(ctx, task.instance, task.jobName, map[bool]string{true: "start", false: "tick"}[startup])
		}(task)
	}
	waitGroup.Wait()
}

// due reports whether a job's interval elapsed since its last run.
// Startup runs bypass the interval.
func (s *GormService) due(providerID, jobName string, every time.Duration) bool {
	if every <= 0 {
		return true
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	last, ok := s.lastRun[providerID+"\x00"+jobName]
	if !ok {
		return true
	}
	return last.Add(every).Before(nowUTC())
}

// TriggerJob runs one job of one provider in the background, for
// ctx.jobs:trigger. A job that is running already is not started twice.
func (s *GormService) TriggerJob(providerID, jobName string) error {
	ctx := context.Background()
	instance, err := s.providerSource.Get(ctx, providerID)
	if err != nil {
		return err
	}
	if _, ok := s.jobBackend.Jobs(instance.TypeKey)[jobName]; !ok {
		return fmt.Errorf("job %q not found for provider %q", jobName, providerID)
	}
	if !s.claim(instance.ID, jobName) {
		return nil
	}
	go func() {
		defer s.release(instance.ID, jobName)
		s.runOne(ctx, instance, jobName, "manual")
	}()
	return nil
}

// claim marks a job running. False means another worker owns it.
func (s *GormService) claim(providerID, jobName string) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	key := providerID + "\x00" + jobName
	if s.running[key] {
		return false
	}
	s.running[key] = true
	return true
}

func (s *GormService) release(providerID, jobName string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	key := providerID + "\x00" + jobName
	delete(s.running, key)
	s.lastRun[key] = nowUTC()
}

// launch runs one job synchronously in the caller goroutine (dashboard
// trigger). Overlap refuses with a busy error instead of queueing.
func (s *GormService) launch(ctx context.Context, instance *models.ProviderInstance, jobName, reason string) error {
	if !s.claim(instance.ID, jobName) {
		s.logDebug("Maintenance job busy, refusing trigger", "provider_id", instance.ID, "type", instance.TypeKey, "job", jobName, "reason", reason)
		return &jobBusyError{providerID: instance.ID, job: jobName}
	}
	defer s.release(instance.ID, jobName)
	s.runOne(ctx, instance, jobName, reason)
	return nil
}

func (s *GormService) runOne(ctx context.Context, instance *models.ProviderInstance, jobName, reason string) {
	if err := s.jobBackend.RunJob(ctx, instance.TypeKey, jobName, reason, instance.ID, instance.Config); err != nil {
		s.logError("Maintenance job fails",
			"provider_id", instance.ID, "type", instance.TypeKey, "job", jobName, "reason", reason, "error", err)
		return
	}
	s.logDebug("Maintenance job completed",
		"provider_id", instance.ID, "type", instance.TypeKey, "job", jobName, "reason", reason)
}

// syncProviderModels warms the model metadata cache for providers that opted
// into automatic sync (config.models_auto_sync), then imports the new models.
// The MergedView TTL (1h) throttles actual upstream calls; disabled providers
// are skipped. A missing catalog disables the pass; failures log and continue.
func (s *GormService) syncProviderModels(ctx context.Context) {
	if s.modelCatalog == nil || s.providerSource == nil {
		s.logDebug("Maintenance sync dependencies missing, skipping sync")
		return
	}
	providers, err := s.providerSource.List(ctx)
	if err != nil {
		s.logWarn("Maintenance list providers for model sync fails", "error", err)
		return
	}
	if len(providers) == 0 {
		s.logDebug("Maintenance model sync completed without work")
		return
	}
	for _, providerInstance := range providers {
		if ctx.Err() != nil {
			s.logDebug("Maintenance model sync cancelled, stopping", "error", ctx.Err())
			return
		}
		if providerInstance == nil {
			s.logDebug("Maintenance provider missing, skipping sync")
			continue
		}
		if providerInstance.Disabled {
			s.logDebug("Maintenance provider disabled, skipping sync", "provider_id", providerInstance.ID)
			continue
		}
		enabled, _ := providerInstance.Config[provider.ModelsAutoSyncKey].(bool)
		if !enabled {
			s.logDebug("Maintenance automatic sync disabled, skipping", "provider_id", providerInstance.ID)
			continue
		}
		views, err := s.modelCatalog.MergedView(ctx, providerInstance.ID)
		if errors.Is(err, luaplugin.ErrPluginDisabled) {
			s.logDebug("Maintenance plugin disabled, skipping sync", "provider_id", providerInstance.ID)
			continue
		}
		if err != nil {
			s.logWarn("Maintenance model auto-sync fails", "provider_id", providerInstance.ID, "error", err)
			continue
		}
		s.logDebug("Maintenance model auto-sync completed", "provider_id", providerInstance.ID)
		if _, _, err := s.importNewModels(ctx, providerInstance, views); err != nil {
			s.logWarn("Maintenance model import fails", "provider_id", providerInstance.ID, "error", err)
		}
		// The cache is warm now; rebuild managed virtual models from it so
		// they never linger missing until a dashboard toggle.
		s.syncVirtualModels(ctx, providerInstance.ID)
	}
}

// logInfo records an informational line when a logger is wired.
func (s *GormService) logInfo(message string, arguments ...any) {
	if s.logger != nil {
		s.logger.Info(message, arguments...)
	}
}

// logWarn records a warning line when a logger is wired.
func (s *GormService) logWarn(message string, arguments ...any) {
	if s.logger != nil {
		s.logger.Warn(message, arguments...)
	}
}

// logError records an error line when a logger is wired.
func (s *GormService) logError(message string, arguments ...any) {
	if s.logger != nil {
		s.logger.Error(message, arguments...)
	}
}

// logDebug records a debug line when a logger is wired.
func (s *GormService) logDebug(message string, arguments ...any) {
	if s.logger != nil {
		s.logger.Debug(message, arguments...)
	}
}
