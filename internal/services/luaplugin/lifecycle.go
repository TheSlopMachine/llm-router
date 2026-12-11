package luaplugin

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	lua "github.com/yuin/gopher-lua"
)

// Lifecycle hook reasons. initialize runs once per plugin event; ctx carries
// reason only. deinitialize with reason "disable" for a provider transition
// additionally carries the disabled provider identity (provider_id plus
// provider_config); the plugin-disable path reuses "disable" with reason
// only and no provider identity.
const (
	InitializeReasonInstall = "install"
	InitializeReasonUpdate  = "update"
	InitializeReasonStartup = "startup"
	InitializeReasonEnable  = "enable"
)

const (
	DeinitializeReasonDelete   = "delete"
	DeinitializeReasonUpdate   = "update"
	DeinitializeReasonShutdown = "shutdown"
	DeinitializeReasonDisable  = "disable"
)

// lifecycleHookTimeout bounds one hook call. Every hook fails open: timeout,
// crash or terminal error logs and the triggering operation proceeds.
const lifecycleHookTimeout = 30 * time.Second

// dockerCleanupTimeout bounds the Docker cleanup after a delete or disable
// hook. It runs after the hook, with its own budget.
const dockerCleanupTimeout = 2 * time.Minute

// lifecycleMaxWorkers bounds concurrent hook calls. Sweeps fan out across
// plugin types instead of running sequentially; one slow upstream never
// holds the whole sweep.
const lifecycleMaxWorkers = 4

// validLifecycleReason reports whether reason selects a known hook event.
// Unknown reasons fail closed: no hook runs.
func validLifecycleReason(handler, reason string) bool {
	switch handler {
	case string(HandlerInitialize):
		switch reason {
		case InitializeReasonInstall, InitializeReasonUpdate, InitializeReasonStartup, InitializeReasonEnable:
			return true
		}
	case string(HandlerDeinitialize):
		switch reason {
		case DeinitializeReasonDelete, DeinitializeReasonUpdate, DeinitializeReasonShutdown, DeinitializeReasonDisable:
			return true
		}
	}
	return false
}

// recordDeclares reports whether a stored record snapshot declares a handler
// for a type key. Snapshots may postdate the registry (update deinitializes
// the replaced source), so lifecycle paths check the record they run.
func recordDeclares(record *PluginRecord, typeKey, handler string) bool {
	if record == nil {
		return false
	}
	for _, name := range record.Handlers[typeKey] {
		if name == handler {
			return true
		}
	}
	return false
}

// runLifecycleHook invokes one optional lifecycle slot of one type key.
// Missing slots skip silently; every other outcome logs through the shared
// crash path and returns the error to the caller for fan-out accounting.
func (s *Service) runLifecycleHook(
	goCtx context.Context,
	record *PluginRecord,
	typeKey, handler, reason, providerID string,
	providerConfig map[string]any,
) error {
	if !validLifecycleReason(handler, reason) {
		return &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: handler + " called with unknown reason " + reason}
	}
	hookCtx, cancel := context.WithTimeout(goCtx, lifecycleHookTimeout)
	defer cancel()
	caps := capabilitiesForRecord(record, typeKey)
	hookErr := error(nil)
	metadata := HandlerMeta{ProviderID: providerID, TypeKey: typeKey, ProviderConfig: providerConfig}
	err := s.handlerCallEx(hookCtx, record, metadata, handler, func(L *lua.LState) {
		table := ctxTable(L, "", providerConfig)
		table.RawSetString("reason", lua.LString(reason))
		if providerID != "" {
			table.RawSetString("provider_id", lua.LString(providerID))
		}
		L.Push(table)
	}, 1, func(L *lua.LState) error {
		value := L.Get(-1)
		if value == lua.LNil {
			return nil
		}
		if boolean, ok := value.(lua.LBool); ok && bool(boolean) {
			return nil
		}
		if terminal, ok := asTerminalError(value); ok {
			hookErr = terminal
			return nil
		}
		cause := handler + " must return nil, true or an error table"
		s.recordCrash(record.ID, typeKey, cause)
		hookErr = &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: cause}
		return hookErr
	}, &callConfiguration{
		providerID:           providerID,
		providerConfig:       providerConfig,
		timeoutMs:            defaultHTTPTimeoutMs,
		capabilitiesOverride: &caps,
		lifecycleHook:        true,
	})
	if err != nil {
		return err
	}
	return hookErr
}

// RunInitialize runs the initialize slot of every declaring type in a plugin
// record with one reason. Calls fan out concurrently; the call waits for all
// of them. Detach (go) at call sites that must not wait: install and update
// handlers. Unknown reasons fail closed before any hook runs.
func (s *Service) RunInitialize(goCtx context.Context, record *PluginRecord, reason string) error {
	return s.runRecordHooks(goCtx, []*PluginRecord{record}, string(HandlerInitialize), reason, "", nil)
}

// RunDeinitialize runs the deinitialize slot of every declaring type in a
// plugin record with one reason. providerID and providerConfig travel only
// for the disable reason; every other reason passes empty values. Calls fan
// out concurrently; the call waits for all of them. Detach (go) at call
// sites that must not wait: delete, disable and shutdown paths.
func (s *Service) RunDeinitialize(goCtx context.Context, record *PluginRecord, reason, providerID string, providerConfig map[string]any) error {
	return s.runRecordHooks(goCtx, []*PluginRecord{record}, string(HandlerDeinitialize), reason, providerID, providerConfig)
}

// RunStartupInitializers runs initialize with reason startup for every
// enabled plugin type that declares it and waits for them. The router already
// serves requests, so each plugin's hooks run as one step of its lifecycle
// order: Docker calls of its handlers wait for them, and an install or delete
// from the dashboard runs after them. Disabled plugins stay skipped: they
// left the registry on disable and re-enter on enable. The caller bounds the
// whole sweep with its gate context (the server startup gate); slow hooks
// cancel with it.
func (s *Service) RunStartupInitializers(goCtx context.Context) error {
	records, err := s.ListSQLite(goCtx)
	if err != nil {
		return err
	}
	handler := string(HandlerInitialize)
	workers := make(chan struct{}, lifecycleMaxWorkers)
	var group sync.WaitGroup
	var firstErr atomicError
	for _, record := range enabledRecords(records) {
		tasks := hookTasks([]*PluginRecord{record}, handler, "", nil)
		if len(tasks) == 0 {
			continue
		}
		group.Add(1)
		s.launchOrdered(record.ID, func() {
			defer group.Done()
			firstErr.store(s.runHookTasks(goCtx, tasks, handler, InitializeReasonStartup, workers))
		})
	}
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return firstErr.load()
	case <-goCtx.Done():
		return goCtx.Err()
	}
}

// RunShutdownDeinitializers runs deinitialize with reason shutdown for every
// enabled plugin type that declares it. Disabled plugins stay skipped: they
// already ran deinitialize on disable. The caller bounds the whole sweep
// with its gate context; shutdown proceeds when the gate expires.
func (s *Service) RunShutdownDeinitializers(goCtx context.Context) error {
	records, err := s.ListSQLite(goCtx)
	if err != nil {
		return err
	}
	return s.runRecordHooks(goCtx, enabledRecords(records), string(HandlerDeinitialize), DeinitializeReasonShutdown, "", nil)
}

// enabledRecords filters installed plugin records to enabled, API-compatible
// rows only. Disabled or incompatible rows stay inventoried but never run
// hooks, jobs, proxy sources, or handlers.
func enabledRecords(records []*PluginRecord) []*PluginRecord {
	filtered := make([]*PluginRecord, 0, len(records))
	for _, record := range records {
		if record == nil || record.Disabled || CheckPluginAPI(&Manifest{PluginAPI: record.PluginAPI}) != nil {
			continue
		}
		filtered = append(filtered, record)
	}
	return filtered
}

// lifecycleOrder runs the lifecycle steps of one plugin ID one at a time,
// in launch order. A step is an initialize sweep, or a deinitialize hook plus
// its Docker cleanup. Docker calls outside lifecycle hooks wait for the steps
// launched before them, so no call observes objects still being created or
// removed.
type lifecycleOrder struct {
	mu    sync.Mutex
	tails map[string]chan struct{}
}

// enqueue appends one step for a plugin. The step starts once previous
// closes (nil: at once) and calls finish when it ends.
func (order *lifecycleOrder) enqueue(pluginID string) (previous <-chan struct{}, finish func()) {
	order.mu.Lock()
	defer order.mu.Unlock()
	if order.tails == nil {
		order.tails = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	if tail, queued := order.tails[pluginID]; queued {
		previous = tail
	}
	order.tails[pluginID] = done
	return previous, func() {
		order.mu.Lock()
		defer order.mu.Unlock()
		close(done)
		if order.tails[pluginID] == done {
			delete(order.tails, pluginID)
		}
	}
}

// awaitSteps blocks until every lifecycle step of a plugin launched so far
// has finished, or ctx ends.
func (order *lifecycleOrder) awaitSteps(ctx context.Context, pluginID string) error {
	order.mu.Lock()
	pending := order.tails[pluginID]
	order.mu.Unlock()
	if pending == nil {
		return nil
	}
	select {
	case <-pending:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// launchOrdered runs one lifecycle step detached, after every step launched
// earlier for the same plugin.
func (s *Service) launchOrdered(pluginID string, step func()) {
	previous, finish := s.lifecycle.enqueue(pluginID)
	go func() {
		defer finish()
		if previous != nil {
			<-previous
		}
		step()
	}()
}

// launchReplacementHooks deinitializes a replaced version and initializes
// its successor, both with reason update. Disabled versions run no hooks.
func (s *Service) launchReplacementHooks(previous, next *PluginRecord) {
	if !previous.Disabled {
		s.launchLifecycleHook(previous, string(HandlerDeinitialize), DeinitializeReasonUpdate)
	}
	if !next.Disabled {
		s.launchLifecycleHook(next, string(HandlerInitialize), InitializeReasonUpdate)
	}
}

// launchLifecycleHook runs one record sweep detached, ordered after the
// earlier lifecycle steps of the same plugin. Lua execution stays outside
// transactions; failures log and never block the caller. Install and update
// paths use it so dashboard calls return while hooks finish in the
// background. A delete waits for its hook (DeleteSQLite).
func (s *Service) launchLifecycleHook(record *PluginRecord, handler, reason string) {
	if record == nil {
		return
	}
	s.launchOrdered(record.ID, func() {
		hookCtx, cancel := context.WithTimeout(context.Background(), lifecycleHookTimeout)
		defer cancel()
		var err error
		if handler == string(HandlerInitialize) {
			err = s.RunInitialize(hookCtx, record, reason)
		} else {
			err = s.RunDeinitialize(hookCtx, record, reason, "", nil)
		}
		if err != nil {
			if logger := s.getLogger(); logger != nil {
				logger.Warn("Plugin lifecycle hook fails",
					"plugin_id", record.ID, "endpoint", handler, "reason", reason, "error", err.Error())
			}
		}
		if handler == string(HandlerDeinitialize) {
			s.afterDeinitialize(record, reason)
		} else {
			s.afterInitialize(record, reason)
		}
	})
}

// afterDeinitialize stops the containers of a disabled plugin once its own
// hook has run. DeleteSQLite removes the objects of a deleted plugin itself
// and waits for the removal.
func (s *Service) afterDeinitialize(record *PluginRecord, reason string) {
	if reason != DeinitializeReasonDisable {
		return
	}
	s.stopDocker(record, reason)
}

// stopDocker stops the containers of a Docker plugin. Failures log.
func (s *Service) stopDocker(record *PluginRecord, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), dockerCleanupTimeout)
	defer cancel()
	dockerService := s.dockerHost()
	if dockerService == nil {
		return
	}
	_, declared, err := s.dockerPolicy(record)
	if err != nil || !declared {
		return
	}
	if err := dockerService.StopPlugin(ctx, record.ID); err != nil {
		if logger := s.getLogger(); logger != nil {
			logger.Warn("Plugin Docker cleanup fails", "plugin_id", record.ID, "reason", reason, "error", err.Error())
		}
	}
}

// removeDockerObjects removes every Docker object of a deleted plugin:
// containers, gateway, networks, volumes and built images. A plugin whose
// manifest declares no Docker owns none. A manifest that no longer parses
// may have declared it, so that plugin goes through the removal too.
func (s *Service) removeDockerObjects(ctx context.Context, record *PluginRecord) error {
	dockerService := s.dockerHost()
	if dockerService == nil {
		return nil
	}
	if _, declared, err := s.dockerPolicy(record); err == nil && !declared {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, dockerCleanupTimeout)
	defer cancel()
	if err := dockerService.RemovePlugin(ctx, record.ID); err != nil {
		return fmt.Errorf("remove docker objects of plugin %q: %w", record.ID, err)
	}
	return nil
}

// NotifyProviderDisabled fires deinitialize with reason disable for the
// types served by one provider snapshot. It is the single entry point for
// provider-disable lifecycle events: the provider service calls it exactly
// when a provider transitions from enabled to disabled or is deleted while
// enabled, after the change is stored. Lookup misses (built-in Go
// backends, uninstalled plugins) and types without the slot skip silently.
// When no provider of the plugin stays enabled, its containers stop after
// the hook. Execution runs detached in the plugin's lifecycle order and
// never blocks the caller.
func (s *Service) NotifyProviderDisabled(instance *models.ProviderInstance) {
	if instance == nil {
		return
	}
	record, err := s.Lookup(instance.TypeKey)
	if err != nil {
		s.logLookupFailed(instance.TypeKey, string(HandlerDeinitialize), err)
		return
	}
	providerID := instance.ID
	providerConfig := instance.Config
	s.launchOrdered(record.ID, func() {
		hookCtx, cancel := context.WithTimeout(context.Background(), lifecycleHookTimeout)
		defer cancel()
		if hookErr := s.RunDeinitialize(hookCtx, record, DeinitializeReasonDisable, providerID, providerConfig); hookErr != nil {
			if logger := s.getLogger(); logger != nil {
				logger.Warn("Plugin deinitialize on provider disable fails",
					"plugin_id", record.ID, "provider_id", providerID, "error", hookErr.Error())
			}
		}
		checkCtx, cancelCheck := context.WithTimeout(context.Background(), lifecycleHookTimeout)
		defer cancelCheck()
		idle, err := s.pluginIdle(checkCtx, record)
		if err != nil {
			if logger := s.getLogger(); logger != nil {
				logger.Warn("Plugin Docker cleanup fails", "plugin_id", record.ID, "provider_id", providerID, "error", err.Error())
			}
			return
		}
		if idle {
			s.stopDocker(record, DeinitializeReasonDisable)
		}
	})
}

// lifecycleTask is one hook invocation of one type served by one record.
type lifecycleTask struct {
	record         *PluginRecord
	typeKey        string
	providerID     string
	providerConfig map[string]any
}

// runRecordHooks fans out one handler across the declaring types of the
// given records with a bounded worker pool. Declaring nothing succeeds
// without a call. One hook failure never skips the others; the first error
// returns after every worker finishes.
func (s *Service) runRecordHooks(
	goCtx context.Context,
	records []*PluginRecord,
	handler, reason, providerID string,
	providerConfig map[string]any,
) error {
	if !validLifecycleReason(handler, reason) {
		return fmt.Errorf("luaplugin: %s called with unknown reason %q", handler, reason)
	}
	return s.runHookTasks(goCtx, hookTasks(records, handler, providerID, providerConfig), handler, reason, make(chan struct{}, lifecycleMaxWorkers))
}

// hookTasks lists one task per declaring type of the given records, in type
// key order.
func hookTasks(records []*PluginRecord, handler, providerID string, providerConfig map[string]any) []lifecycleTask {
	var tasks []lifecycleTask
	seen := map[string]bool{}
	for _, record := range records {
		if record == nil {
			continue
		}
		keys := append([]string(nil), record.TypeKeys...)
		sort.Strings(keys)
		for _, key := range keys {
			if seen[record.ID+"\x00"+key] || !recordDeclares(record, key, handler) {
				continue
			}
			seen[record.ID+"\x00"+key] = true
			tasks = append(tasks, lifecycleTask{record: record, typeKey: key, providerID: providerID, providerConfig: providerConfig})
		}
	}
	return tasks
}

// runHookTasks runs the tasks concurrently, each holding one slot of workers
// while it runs, and waits for them. One failure never skips the others; the
// first error returns.
func (s *Service) runHookTasks(goCtx context.Context, tasks []lifecycleTask, handler, reason string, workers chan struct{}) error {
	var group sync.WaitGroup
	var firstErr atomicError
loop:
	for _, task := range tasks {
		select {
		case <-goCtx.Done():
			break loop
		case workers <- struct{}{}:
		}
		group.Add(1)
		go func(task lifecycleTask) {
			defer group.Done()
			defer func() { <-workers }()
			if err := s.runLifecycleHook(goCtx, task.record, task.typeKey, handler, reason, task.providerID, task.providerConfig); err != nil {
				firstErr.store(err)
			}
		}(task)
	}
	group.Wait()
	return firstErr.load()
}

// atomicError keeps the first hook error across fan-out workers.
type atomicError struct {
	mu  sync.Mutex
	err error
}

func (a *atomicError) store(err error) {
	if err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err == nil {
		a.err = err
	}
}

func (a *atomicError) load() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}
