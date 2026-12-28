package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Credential hook names.
const (
	HookOnCreate = "on_create"
	HookOnUpdate = "on_update"
	HookOnDelete = "on_delete"
)

// Provider hook reasons.
const (
	ReasonBoot      = "boot"
	ReasonInstall   = "install"
	ReasonUpdate    = "update"
	ReasonEnable    = "enable"
	ReasonShutdown  = "shutdown"
	ReasonDisable   = "disable"
	ReasonUninstall = "uninstall"
)

// Outbox retry rules of on_delete.
const (
	outboxFirstDelay = time.Minute
	outboxMaxDelay   = 6 * time.Hour
	outboxLifetime   = pluginspec.DeleteHookLifetime
	outboxTick       = time.Minute
	dockerCleanup    = 2 * time.Minute
)

// lifecycleOrder runs the lifecycle steps of one plugin one at a time, in
// launch order. Docker calls outside hooks wait for the steps launched
// before them, so no call sees objects still being created or removed.
type lifecycleOrder struct {
	mutex sync.Mutex
	tails map[string]chan struct{}
}

func (order *lifecycleOrder) enqueue(pluginID string) (<-chan struct{}, func()) {
	order.mutex.Lock()
	defer order.mutex.Unlock()
	if order.tails == nil {
		order.tails = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	previous := order.tails[pluginID]
	order.tails[pluginID] = done
	return previous, func() {
		order.mutex.Lock()
		defer order.mutex.Unlock()
		close(done)
		if order.tails[pluginID] == done {
			delete(order.tails, pluginID)
		}
	}
}

// await blocks until every step of a plugin launched so far finished.
func (order *lifecycleOrder) await(ctx context.Context, pluginID string) error {
	order.mutex.Lock()
	pending := order.tails[pluginID]
	order.mutex.Unlock()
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

// runOrdered runs step after the earlier steps of the plugin and waits for
// it.
func (s *Service) runOrdered(pluginID string, step func()) {
	previous, finish := s.lifecycle.enqueue(pluginID)
	defer finish()
	if previous != nil {
		<-previous
	}
	step()
}

// launchOrdered runs step detached, after the earlier steps of the plugin.
func (s *Service) launchOrdered(pluginID string, step func()) {
	previous, finish := s.lifecycle.enqueue(pluginID)
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		defer finish()
		if previous != nil {
			<-previous
		}
		step()
	}()
}

// hookProvider returns the first provider key of a plugin that declares a
// plugin-level hook.
func hookProvider(record *PluginRecord, hook string) string {
	if record.Descriptor == nil {
		return ""
	}
	for _, key := range record.Descriptor.ProviderKeys {
		if record.Descriptor.Providers[key].HasHook(hook) {
			return key
		}
	}
	return ""
}

// runPluginHook runs install, update or uninstall once for the plugin.
// Failures log and never block the operation.
func (s *Service) runPluginHook(ctx context.Context, pluginRecord *PluginRecord, hook, fromVersion string) {
	if err := s.pluginHook(ctx, pluginRecord, hook, fromVersion); err != nil {
		s.getLogger().Warn("Plugin lifecycle hook fails", "plugin", pluginRecord.ID, "event", hook, "error", err.Error())
	}
}

func (s *Service) pluginHook(ctx context.Context, pluginRecord *PluginRecord, hook, fromVersion string) error {
	key := hookProvider(pluginRecord, hook)
	if key == "" {
		return nil
	}
	event := map[string]any{"hook": hook}
	if fromVersion != "" {
		event["from_version"] = fromVersion
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: key, kind: kindLifecycle, timeout: lifecycleTimeout, event: event, pluginLevel: true}, func(inv *invocation) error {
		_, err := inv.callFunction(inv.functions.lifecycle[hook], 0, inv.ctxValue())
		return err
	})
}

// runProviderHook runs start or stop for one provider. Failures log.
func (s *Service) runProviderHook(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, hook, reason string) {
	if err := s.providerHook(ctx, pluginRecord, instance, hook, reason); err != nil {
		s.getLogger().Warn("Provider lifecycle hook fails", "plugin", pluginRecord.ID, "provider_id", instance.ID, "event", hook, "reason", reason, "error", err.Error())
	}
}

func (s *Service) providerHook(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, hook, reason string) error {
	provider := pluginRecord.Provider(instance.TypeKey)
	if provider == nil || !provider.HasHook(hook) {
		return nil
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindLifecycle, timeout: lifecycleTimeout, event: map[string]any{"hook": hook, "reason": reason}}, func(inv *invocation) error {
		_, err := inv.callFunction(inv.functions.lifecycle[hook], 0, inv.ctxValue())
		return err
	})
}

// RunLifecycleHook runs one lifecycle hook now and returns its failure, for
// the plugin test runner. install, update and uninstall are plugin hooks:
// detail is the version updated from. start and stop run for the provider:
// detail is the reason.
func (s *Service) RunLifecycleHook(ctx context.Context, instance *models.ProviderInstance, hook, detail string) error {
	pluginRecord, err := s.Lookup(instance.TypeKey)
	if err != nil {
		return err
	}
	switch hook {
	case "install", "update", "uninstall":
		return s.pluginHook(ctx, pluginRecord, hook, detail)
	case "start", "stop":
		return s.providerHook(ctx, pluginRecord, instance, hook, detail)
	}
	return fmt.Errorf("unknown lifecycle hook %q", hook)
}

// Close stops the background work and closes the idle states. Calls in
// flight finish first. A state that returns after Close is closed instead
// of pooled.
func (s *Service) Close() {
	s.closeMu.Lock()
	s.closed.Store(true)
	s.closeMu.Unlock()
	s.stopAllViews()
	s.stopBackground()
	s.runs.Wait()
	s.pool.Drop("")
}

// enabledInstances lists the enabled providers of a plugin.
func (s *Service) enabledInstances(ctx context.Context, pluginRecord *PluginRecord) ([]*models.ProviderInstance, error) {
	_, _, providers, _ := s.wiring()
	if providers == nil {
		return nil, nil
	}
	var result []*models.ProviderInstance
	for _, key := range pluginRecord.TypeKeys() {
		instances, err := providers.ListByType(ctx, key)
		if err != nil {
			return nil, err
		}
		for _, instance := range instances {
			if !instance.Disabled {
				result = append(result, instance)
			}
		}
	}
	return result, nil
}

// startProviders runs start for every enabled provider of a plugin.
func (s *Service) startProviders(ctx context.Context, pluginRecord *PluginRecord, reason string) {
	instances, err := s.enabledInstances(ctx, pluginRecord)
	if err != nil {
		s.getLogger().Warn("Plugin providers not listed", "plugin", pluginRecord.ID, "error", err.Error())
		return
	}
	for _, instance := range instances {
		s.runProviderHook(ctx, pluginRecord, instance, HookStart, reason)
	}
}

// stopProviders runs stop for every enabled provider of a plugin and
// clears their status lines.
func (s *Service) stopProviders(ctx context.Context, pluginRecord *PluginRecord, reason string) {
	instances, err := s.enabledInstances(ctx, pluginRecord)
	if err != nil {
		s.getLogger().Warn("Plugin providers not listed", "plugin", pluginRecord.ID, "error", err.Error())
		return
	}
	_, _, providers, _ := s.wiring()
	for _, instance := range instances {
		s.runProviderHook(ctx, pluginRecord, instance, HookStop, reason)
		if providers != nil {
			if err := providers.SetStatus(ctx, instance.ID, nil); err != nil {
				s.getLogger().Warn("Provider status not cleared", "provider_id", instance.ID, "error", err.Error())
			}
		}
	}
}

// RunStartupInitializers runs start with reason boot for every enabled
// provider of every enabled plugin, plugins in parallel and each plugin in
// its own order.
func (s *Service) RunStartupInitializers(ctx context.Context) error {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return err
	}
	var group sync.WaitGroup
	for _, pluginRecord := range records {
		if pluginRecord.Disabled || pluginRecord.Descriptor == nil {
			continue
		}
		pluginRecord := pluginRecord
		group.Add(1)
		go func() {
			defer group.Done()
			s.runOrdered(pluginRecord.ID, func() {
				s.startProviders(ctx, pluginRecord, ReasonBoot)
			})
		}()
	}
	group.Wait()
	s.startOutbox()
	return ctx.Err()
}

// RunShutdownDeinitializers runs stop with reason shutdown for every
// enabled provider, then stops the background work.
func (s *Service) RunShutdownDeinitializers(ctx context.Context) error {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return err
	}
	var group sync.WaitGroup
	for _, pluginRecord := range records {
		if pluginRecord.Disabled || pluginRecord.Descriptor == nil {
			continue
		}
		pluginRecord := pluginRecord
		group.Add(1)
		go func() {
			defer group.Done()
			s.runOrdered(pluginRecord.ID, func() {
				s.stopProviders(ctx, pluginRecord, ReasonShutdown)
			})
		}()
	}
	group.Wait()
	s.stopBackground()
	return ctx.Err()
}

// NotifyProviderEnabled runs start for a provider that became active.
func (s *Service) NotifyProviderEnabled(instance *models.ProviderInstance) {
	pluginRecord, err := s.Lookup(instance.TypeKey)
	if err != nil {
		return
	}
	snapshot := *instance
	s.launchOrdered(pluginRecord.ID, func() {
		ctx, cancel := context.WithTimeout(s.backgroundContext(), lifecycleTimeout)
		defer cancel()
		s.runProviderHook(ctx, pluginRecord, &snapshot, HookStart, ReasonEnable)
	})
}

// NotifyProviderDisabled runs stop for a provider that became inactive and
// stops the plugin containers once no provider of the plugin is enabled.
func (s *Service) NotifyProviderDisabled(instance *models.ProviderInstance) {
	pluginRecord, err := s.Lookup(instance.TypeKey)
	if err != nil {
		return
	}
	snapshot := *instance
	s.launchOrdered(pluginRecord.ID, func() {
		ctx, cancel := context.WithTimeout(s.backgroundContext(), lifecycleTimeout)
		defer cancel()
		s.runProviderHook(ctx, pluginRecord, &snapshot, HookStop, ReasonDisable)
		_, _, providers, _ := s.wiring()
		if providers != nil {
			if err := providers.SetStatus(ctx, snapshot.ID, nil); err != nil {
				s.getLogger().Warn("Provider status not cleared", "provider_id", snapshot.ID, "error", err.Error())
			}
		}
		idle, err := s.pluginIdle(ctx, pluginRecord)
		if err != nil {
			s.getLogger().Warn("Plugin Docker cleanup fails", "plugin", pluginRecord.ID, "error", err.Error())
			return
		}
		if idle {
			s.stopDocker(pluginRecord)
		}
	})
}

// stopDocker stops the containers of a Docker plugin. Failures log.
func (s *Service) stopDocker(pluginRecord *PluginRecord) {
	service := s.dockerHost()
	if service == nil || pluginRecord.Manifest().Docker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerCleanup)
	defer cancel()
	if err := service.StopPlugin(ctx, pluginRecord.ID); err != nil {
		s.getLogger().Warn("Plugin Docker cleanup fails", "plugin", pluginRecord.ID, "error", err.Error())
	}
}

// removeDockerObjects removes every Docker object of a removed plugin.
func (s *Service) removeDockerObjects(ctx context.Context, pluginRecord *PluginRecord) error {
	service := s.dockerHost()
	if service == nil || pluginRecord.Manifest().Docker == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, dockerCleanup)
	defer cancel()
	if err := service.RemovePlugin(ctx, pluginRecord.ID); err != nil {
		return fmt.Errorf("remove docker objects of plugin %q: %w", pluginRecord.ID, err)
	}
	return nil
}

// Jobs and the job trigger.

// SetJobTrigger wires ctx.jobs:trigger to the job scheduler, which owns
// the no-overlap rule.
func (s *Service) SetJobTrigger(trigger func(providerID, job string) error) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.jobTrigger = trigger
}

// RunJob runs one job of one provider.
func (s *Service) RunJob(ctx context.Context, typeKey, jobName, reason, providerID string, providerConfig map[string]any) error {
	pluginRecord, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return err
	}
	job, ok := provider.Jobs[jobName]
	if !ok {
		return fmt.Errorf("provider key %q declares no job %q", typeKey, jobName)
	}
	instance, err := s.instanceFor(ctx, providerID, typeKey, providerConfig)
	if err != nil {
		return err
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: typeKey, instance: instance, kind: kindJob, timeout: job.Timeout, event: map[string]any{"job": jobName, "reason": reason}}, func(inv *invocation) error {
		_, err := inv.callFunction(inv.functions.jobs[jobName], 0, inv.ctxValue())
		return err
	})
}

// instanceFor reads the provider instance, or builds one from the config
// the caller holds.
func (s *Service) instanceFor(ctx context.Context, providerID, typeKey string, config map[string]any) (*models.ProviderInstance, error) {
	_, _, providers, _ := s.wiring()
	if providers != nil && providerID != "" {
		instance, err := providers.Get(ctx, providerID)
		if err == nil {
			return instance, nil
		}
		if config == nil {
			return nil, err
		}
	}
	return &models.ProviderInstance{ID: providerID, TypeKey: typeKey, Config: config}, nil
}

// jobsValue builds ctx.jobs.
func (inv *invocation) jobsValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	table.RawSetString("trigger", L.NewFunction(func(L *lua.LState) int {
		name := L.CheckString(2)
		if _, ok := inv.provider.Jobs[name]; !ok {
			L.ArgError(2, "the provider declares no job "+name)
		}
		inv.service.wiringMu.RLock()
		trigger := inv.service.jobTrigger
		inv.service.wiringMu.RUnlock()
		if trigger == nil {
			L.RaiseError("ctx.jobs:trigger: the job scheduler is not available")
		}
		if err := trigger(inv.providerID(), name); err != nil {
			L.RaiseError("ctx.jobs:trigger: %s", err.Error())
		}
		return 0
	}))
	return luavalue.Freeze(L, table, "ctx.jobs")
}

// Credential hooks.

// runCredentialHook runs one credential hook with job services. Hooks of
// one credential run one at a time.
func (s *Service) runCredentialHook(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, hook string, credential, previous *models.Credential) error {
	release, err := s.locks.acquire(ctx, pluginRecord.ID, "\x00credential-hook\x00"+credential.ID, credentialHookTime*2)
	if err != nil {
		return err
	}
	defer release()
	hookContext, cancel := context.WithTimeout(ctx, credentialHookTime)
	defer cancel()
	return s.run(callSpec{ctx: hookContext, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindJob, timeout: credentialHookTime, event: map[string]any{"hook": hook}}, func(inv *invocation) error {
		var function *lua.LFunction
		switch hook {
		case HookOnCreate:
			function = inv.functions.onCreate
		case HookOnUpdate:
			function = inv.functions.onUpdate
		case HookOnDelete:
			function = inv.functions.onDelete
		}
		if function == nil {
			return nil
		}
		arguments := []lua.LValue{inv.ctxValue(), inv.credentialValue(credential, "")}
		if previous != nil {
			arguments = append(arguments, inv.credentialValue(previous, ""))
		}
		_, err := inv.callFunction(function, 0, arguments...)
		return err
	})
}

// hookFailureKey marks a credential status set by a failed on_update.
const hookFailureKey = "router.hook_failed"

// queueCredentialHook runs on_update in the background, in event order per
// credential. A failure sets a warning status until a later run succeeds.
func (s *Service) queueCredentialHook(pluginRecord *PluginRecord, instance *models.ProviderInstance, hook string, credential, previous *models.Credential) {
	instanceCopy, credentialCopy, previousCopy := *instance, *credential, *previous
	s.launchOrdered(pluginRecord.ID+"\x00hooks\x00"+credential.ID, func() {
		ctx, cancel := context.WithTimeout(s.backgroundContext(), credentialHookTime)
		defer cancel()
		err := s.runCredentialHook(ctx, pluginRecord, &instanceCopy, hook, &credentialCopy, &previousCopy)
		_, store, _, _ := s.wiring()
		if store == nil {
			return
		}
		if err != nil {
			s.getLogger().Warn("Credential hook fails", "plugin", pluginRecord.ID, "credential_id", credential.ID, "event", hook, "error", err.Error())
			status := &Status{Text: Text{Key: hookFailureKey, Variables: map[string]any{"hook": hook}}, Tint: "warning", Detail: truncateText(err.Error(), maxStatusText)}
			if statusError := store.SetStatus(ctx, credential.ID, status); statusError != nil {
				s.getLogger().Error("Credential status not set", "credential_id", credential.ID, "error", statusError.Error())
			}
			return
		}
		current, err := store.Status(ctx, credential.ID)
		if err == nil && current != nil && current.Text.Key == hookFailureKey {
			if err := store.SetStatus(ctx, credential.ID, nil); err != nil {
				s.getLogger().Error("Credential status not cleared", "credential_id", credential.ID, "error", err.Error())
			}
		}
	})
}

func (s *Service) enqueueDeleteHook(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, credential *models.Credential, initialErr error) error {
	if err := s.requireStorageHandles(); err != nil {
		return err
	}
	now := time.Now().UTC()
	row := record.PluginHookOutbox{
		ID: uuid.NewString(), PluginID: pluginRecord.ID, ProviderID: instance.ID, TypeKey: instance.TypeKey,
		Hook: HookOnDelete, CredentialID: credential.ID, Label: credential.Label, Data: credential.Data,
		ExpiresAt: credential.ExpiresAt, NextAt: now, CreatedAt: now,
	}
	if initialErr != nil {
		row.Attempts = 1
		row.NextAt = now.Add(outboxFirstDelay)
		row.LastError = truncateText(initialErr.Error(), maxLogValueBytes)
	}
	if err := s.database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return db.Translate(query.Create(ctx, transaction, &row))
	}); err != nil {
		return err
	}
	s.kickOutbox()
	return nil
}

// CredentialDeleted queues on_delete for a removed credential. It runs at
// once in the background and retries with backoff for 7 days.
func (s *Service) CredentialDeleted(ctx context.Context, instance *models.ProviderInstance, credential *models.Credential) error {
	pluginRecord, provider, err := s.ProviderDescriptor(instance.TypeKey)
	if err != nil || provider.Credentials == nil || !provider.Credentials.OnDelete {
		return nil
	}
	return s.enqueueDeleteHook(ctx, pluginRecord, instance, credential, nil)
}

// RunDeleteHooks runs on_delete for every credential of a provider before
// the provider goes, and waits for the runs. Failed hooks enter the outbox
// for retry.
func (s *Service) RunDeleteHooks(ctx context.Context, instance *models.ProviderInstance) {
	pluginRecord, provider, err := s.ProviderDescriptor(instance.TypeKey)
	if err != nil || provider.Credentials == nil || !provider.Credentials.OnDelete {
		return
	}
	_, store, _, _ := s.wiring()
	if store == nil {
		return
	}
	credentials, err := store.List(ctx, instance.ID)
	if err != nil {
		s.getLogger().Warn("Credentials not listed for on_delete", "provider_id", instance.ID, "error", err.Error())
		return
	}
	for _, credential := range credentials {
		if err := s.runCredentialHook(ctx, pluginRecord, instance, HookOnDelete, credential, nil); err != nil {
			if queueErr := s.enqueueDeleteHook(ctx, pluginRecord, instance, credential, err); queueErr != nil {
				s.getLogger().Warn("Credential hook fails and could not be queued", "plugin", pluginRecord.ID, "credential_id", credential.ID, "event", HookOnDelete, "error", err.Error(), "queue_error", queueErr.Error())
				continue
			}
			s.getLogger().Warn("Credential hook fails, retry queued", "plugin", pluginRecord.ID, "credential_id", credential.ID, "event", HookOnDelete, "error", err.Error())
		}
	}
}

// PendingDeleteHooks counts the on_delete retries of a provider.
func (s *Service) PendingDeleteHooks(ctx context.Context, providerID string) (int64, error) {
	if err := s.requireStorageHandles(); err != nil {
		return 0, err
	}
	count, err := query.Count[record.PluginHookOutbox](ctx, s.database, clause.Eq{Column: "provider_id", Value: providerID})
	return count, db.Translate(err)
}

func (s *Service) kickOutbox() {
	select {
	case s.outboxWake <- struct{}{}:
	default:
	}
}

// startOutbox starts the on_delete retry worker once.
func (s *Service) startOutbox() {
	s.outboxOnce.Do(func() {
		s.background.Add(1)
		go func() {
			defer s.background.Done()
			ticker := time.NewTicker(outboxTick)
			defer ticker.Stop()
			ctx := s.backgroundContext()
			for {
				s.drainOutbox(ctx)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-s.outboxWake:
				}
			}
		}()
	})
}

func (s *Service) drainOutbox(ctx context.Context) {
	if s.requireStorageHandles() != nil {
		return
	}
	now := time.Now().UTC()
	rows, err := query.Find[record.PluginHookOutbox](ctx, s.database, clause.Lte{Column: "next_at", Value: now})
	if err != nil {
		if ctx.Err() == nil {
			s.getLogger().Warn("Credential hook outbox not read", "error", err.Error())
		}
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		s.retryOutboxRow(ctx, row, now)
	}
}

func (s *Service) retryOutboxRow(ctx context.Context, row record.PluginHookOutbox, now time.Time) {
	logger := s.getLogger()
	remove := func() {
		if err := s.database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, err := query.Delete[record.PluginHookOutbox](ctx, transaction, clause.Eq{Column: "id", Value: row.ID})
			return db.Translate(err)
		}); err != nil {
			logger.Error("Credential hook outbox row not removed", "credential_id", row.CredentialID, "error", err.Error())
		}
	}
	pluginRecord, err := s.Lookup(row.TypeKey)
	if err != nil || pluginRecord.ID != row.PluginID {
		if errors.Is(err, ErrPluginDisabled) {
			return
		}
		logger.Warn("Credential hook dropped: the plugin is gone", "plugin", row.PluginID, "credential_id", row.CredentialID)
		remove()
		return
	}
	instance := &models.ProviderInstance{ID: row.ProviderID, TypeKey: row.TypeKey}
	_, _, providers, _ := s.wiring()
	if providers != nil {
		if loaded, err := providers.Get(ctx, row.ProviderID); err == nil {
			instance = loaded
		}
	}
	credential := &models.Credential{ID: row.CredentialID, ProviderID: row.ProviderID, Label: row.Label, Data: row.Data, ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt}
	hookError := s.runCredentialHook(ctx, pluginRecord, instance, row.Hook, credential, nil)
	if hookError == nil {
		remove()
		return
	}
	if now.Sub(row.CreatedAt) > outboxLifetime {
		logger.Error("Credential hook gives up after 7 days", "plugin", row.PluginID, "credential_id", row.CredentialID, "event", row.Hook, "error", hookError.Error())
		remove()
		return
	}
	delay := outboxFirstDelay << min(row.Attempts, 16)
	if delay > outboxMaxDelay {
		delay = outboxMaxDelay
	}
	logger.Warn("Credential hook fails, retry queued", "plugin", row.PluginID, "credential_id", row.CredentialID, "event", row.Hook, "attempt", row.Attempts+1, "wait", int64(delay/time.Second), "error", hookError.Error())
	if err := s.database.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		conditions := clause.Eq{Column: "id", Value: row.ID}
		if _, err := query.Update[record.PluginHookOutbox](ctx, transaction, "attempts", row.Attempts+1, conditions); err != nil {
			return db.Translate(err)
		}
		if _, err := query.Update[record.PluginHookOutbox](ctx, transaction, "next_at", now.Add(delay), conditions); err != nil {
			return db.Translate(err)
		}
		_, err := query.Update[record.PluginHookOutbox](ctx, transaction, "last_error", truncateText(hookError.Error(), maxLogValueBytes), conditions)
		return db.Translate(err)
	}); err != nil {
		logger.Error("Credential hook outbox row not updated", "credential_id", row.CredentialID, "error", err.Error())
	}
}

// Background work.

func (s *Service) backgroundContext() context.Context {
	s.backgroundMu.Lock()
	defer s.backgroundMu.Unlock()
	if s.backgroundCtx == nil {
		s.backgroundCtx, s.backgroundCancel = context.WithCancel(context.Background())
	}
	return s.backgroundCtx
}

// stopBackground cancels background work and waits for it.
func (s *Service) stopBackground() {
	s.backgroundMu.Lock()
	cancel := s.backgroundCancel
	s.backgroundMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.background.Wait()
}
