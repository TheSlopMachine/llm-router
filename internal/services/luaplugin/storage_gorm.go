package luaplugin

import (
	"context"
	"fmt"
	"strings"
	"time"

	stdErrors "errors"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	lua "github.com/yuin/gopher-lua"
)

// maxStorageTTL bounds entry lifetimes to 90 days.
const maxStorageTTL = 90 * 24 * time.Hour

// StorageKey identifies one plugin storage entry.
type StorageKey struct {
	PluginID string
	Scope    string
	Key      string
}

// requireStorageKey validates scope and key once for all storage operations.
func requireStorageKey(scope, key string) error {
	if strings.TrimSpace(scope) == "" {
		return fmt.Errorf("storage scope is required")
	}
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("storage key is required")
	}
	return nil
}

// storageBridge serves llm_router.storage.* from one execution under its
// call context.
type storageBridge interface {
	set(pluginID, scope, key string, value any, ttl time.Duration) error
	get(pluginID, scope, key string) (any, error)
	delete(pluginID, scope, key string) error
}

// serviceStorage serves execution storage from the SQLite path.
type serviceStorage struct {
	service *Service
	ctx     context.Context
}

func (b *serviceStorage) callContext() context.Context {
	if b == nil || b.ctx == nil {
		return context.Background()
	}
	return b.ctx
}

func (b *serviceStorage) set(pluginID, scope, key string, value any, ttl time.Duration) error {
	return b.service.SetStorageSQLite(b.callContext(), pluginID, scope, key, value, ttl)
}

func (b *serviceStorage) get(pluginID, scope, key string) (any, error) {
	return b.service.GetStorageSQLite(b.callContext(), pluginID, scope, key)
}

func (b *serviceStorage) delete(pluginID, scope, key string) error {
	return b.service.DeleteStorageSQLite(b.callContext(), pluginID, scope, key)
}

func newStorageTable(L *lua.LState, ctx *executionContext) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("set", L.NewFunction(func(L *lua.LState) int {
		scope := L.CheckString(1)
		key := L.CheckString(2)
		val, verr := fromLuaValue(L.Get(3))
		if verr != nil {
			L.RaiseError("llm_router.storage.set: %s", verr.Error())
			return 0
		}
		var ttl time.Duration
		if options := L.Get(4); options != lua.LNil {
			optionsTable, ok := options.(*lua.LTable)
			if !ok {
				L.RaiseError("llm_router.storage.set: options must be a table")
				return 0
			}
			if tv := optionsTable.RawGetString("ttl"); tv != lua.LNil {
				n, ok := tv.(lua.LNumber)
				if !ok {
					L.RaiseError("llm_router.storage.set: ttl must be a number of seconds")
					return 0
				}
				ttl = time.Duration(float64(n) * float64(time.Second))
			}
		}
		if ctx == nil || ctx.storage == nil {
			L.RaiseError("llm_router.storage: no execution context")
			return 0
		}
		if err := ctx.storage.set(ctx.pluginID, scope, key, val, ttl); err != nil {
			L.RaiseError("llm_router.storage.set: %s", err.Error())
			return 0
		}
		L.Push(lua.LTrue)
		return 1
	}))
	table.RawSetString("get", L.NewFunction(func(L *lua.LState) int {
		scope := L.CheckString(1)
		key := L.CheckString(2)
		if ctx == nil || ctx.storage == nil {
			L.RaiseError("llm_router.storage: no execution context")
			return 0
		}
		val, err := ctx.storage.get(ctx.pluginID, scope, key)
		if err != nil {
			L.RaiseError("llm_router.storage.get: %s", err.Error())
			return 0
		}
		if val == nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(toLuaValue(L, val))
		return 1
	}))
	table.RawSetString("delete", L.NewFunction(func(L *lua.LState) int {
		scope := L.CheckString(1)
		key := L.CheckString(2)
		if ctx == nil || ctx.storage == nil {
			L.RaiseError("llm_router.storage: no execution context")
			return 0
		}
		if err := ctx.storage.delete(ctx.pluginID, scope, key); err != nil {
			L.RaiseError("llm_router.storage.delete: %s", err.Error())
			return 0
		}
		L.Push(lua.LTrue)
		return 1
	}))
	return table
}

// SetStorageSQLite persists one plugin storage entry in one transaction.
// Entries with a TTL live in the cache file; durable entries live in the
// durable database. The write targets the routed handle first, then removes
// the same key from the other handle, so an interrupted write leaves a
// duplicate instead of a loss. The composite primary key replaces the
// NUL-separated bucket string; the value column holds JSON bytes and the
// indexed expiry column carries the TTL deadline. Validation mirrors the
// previous backend so plugin-visible shapes stay identical.
func (service *Service) SetStorageSQLite(ctx context.Context, pluginID string, scope string, key string, value any, timeToLive time.Duration) error {
	if err := requireStorageKey(scope, key); err != nil {
		service.logStorageStoreFailed(pluginID, scope, key, err)
		return err
	}
	if timeToLive < 0 {
		storeError := fmt.Errorf("storage ttl must not be negative")
		service.logStorageStoreFailed(pluginID, scope, key, storeError)
		return storeError
	}
	if timeToLive > maxStorageTTL {
		storeError := fmt.Errorf("storage ttl exceeds 90 days")
		service.logStorageStoreFailed(pluginID, scope, key, storeError)
		return storeError
	}
	if err := service.requireHandle(); err != nil {
		service.logStorageStoreFailed(pluginID, scope, key, err)
		return err
	}
	encoded, err := storageValueToBytes(value)
	if err != nil {
		service.logStorageStoreFailed(pluginID, scope, key, err)
		return err
	}
	var expiresAt *time.Time
	if timeToLive > 0 {
		expiry := util.Now().Add(timeToLive).UTC()
		expiresAt = &expiry
	}
	storageRow := record.PluginStorage{
		PluginID:  pluginID,
		Scope:     scope,
		Key:       key,
		Value:     encoded,
		ExpiresAt: expiresAt,
	}
	target, other := service.database, service.cache
	if timeToLive > 0 {
		target, other = other, target
	}
	conditions := []clause.Expression{clause.Eq{Column: "plugin_id", Value: pluginID}, clause.Eq{Column: "scope", Value: scope}, clause.Eq{Column: "key", Value: key}}
	if err := target.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows := []record.PluginStorage{storageRow}
		if err := query.CreateInBatches(ctx, transaction, &rows, 500, clause.OnConflict{Columns: []clause.Column{{Name: "plugin_id"}, {Name: "scope"}, {Name: "key"}}, UpdateAll: true}); err != nil {
			return db.Translate(err)
		}
		return nil
	}); err != nil {
		service.logStorageStoreFailed(pluginID, scope, key, err)
		return err
	}
	// Probe outside a write transaction so hot TTL writes avoid taking an
	// immediate write lock on the durable database when no durable key exists.
	if _, err := query.First[record.PluginStorage](ctx, other, conditions...); err == nil {
		if err := other.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, err := query.Delete[record.PluginStorage](ctx, transaction, conditions...)
			return db.Translate(err)
		}); err != nil {
			service.logStorageStoreFailed(pluginID, scope, key, err)
			return err
		}
	} else if translated := db.Translate(err); !stdErrors.Is(translated, apierrors.ErrNotFound) {
		service.logStorageStoreFailed(pluginID, scope, key, translated)
		return translated
	}
	service.logStorageStored(pluginID, scope, key, timeToLive)
	return nil
}

// GetStorageSQLite returns one plugin storage entry without taking a write
// transaction on hits or misses. The durable database answers first; the
// cache answers second with the expiry check. Expired rows read as missing
// and are removed only when still expired inside the delete transaction.
func (service *Service) GetStorageSQLite(ctx context.Context, pluginID string, scope string, key string) (any, error) {
	if err := requireStorageKey(scope, key); err != nil {
		service.logStorageLoadFailed(pluginID, scope, key, err)
		return nil, err
	}
	if err := service.requireHandle(); err != nil {
		service.logStorageLoadFailed(pluginID, scope, key, err)
		return nil, err
	}
	conditions := []clause.Expression{clause.Eq{Column: "plugin_id", Value: pluginID}, clause.Eq{Column: "scope", Value: scope}, clause.Eq{Column: "key", Value: key}}
	if row, err := query.First[record.PluginStorage](ctx, service.database, conditions...); err == nil {
		value, decodeError := storageValueFromBytes(row.Value)
		if decodeError != nil {
			service.logStorageLoadFailed(pluginID, scope, key, decodeError)
			return nil, decodeError
		}
		service.logStorageLoaded(pluginID, scope, key)
		return value, nil
	} else if translated := db.Translate(err); !stdErrors.Is(translated, apierrors.ErrNotFound) {
		service.logStorageLoadFailed(pluginID, scope, key, translated)
		return nil, translated
	}
	storageRow, err := query.First[record.PluginStorage](ctx, service.cache, conditions...)
	if err != nil {
		translated := db.Translate(err)
		if stdErrors.Is(translated, apierrors.ErrNotFound) {
			service.logStorageMissing(pluginID, scope, key)
			return nil, nil
		}
		service.logStorageLoadFailed(pluginID, scope, key, translated)
		return nil, translated
	}
	now := util.Now()
	if storageRow.ExpiresAt != nil && !now.Before(*storageRow.ExpiresAt) {
		deleteConditions := append(append([]clause.Expression(nil), conditions...), clause.Lte{Column: "expires_at", Value: now})
		if err := service.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, deleteError := query.Delete[record.PluginStorage](ctx, transaction, deleteConditions...)
			return db.Translate(deleteError)
		}); err != nil {
			service.logStorageLoadFailed(pluginID, scope, key, err)
			return nil, err
		}
		service.logStorageMissing(pluginID, scope, key)
		return nil, nil
	}
	value, decodeError := storageValueFromBytes(storageRow.Value)
	if decodeError != nil {
		service.logStorageLoadFailed(pluginID, scope, key, decodeError)
		return nil, decodeError
	}
	service.logStorageLoaded(pluginID, scope, key)
	return value, nil
}

// TakeStorageSQLite atomically reads and deletes one live TTL entry from the
// cache handle in a single transaction. It returns the decoded value, its
// remaining TTL at read time, and whether a live row was found.
func (service *Service) TakeStorageSQLite(ctx context.Context, pluginID string, scope string, key string) (any, time.Duration, bool, error) {
	if err := requireStorageKey(scope, key); err != nil {
		service.logStorageLoadFailed(pluginID, scope, key, err)
		return nil, 0, false, err
	}
	if err := service.requireHandle(); err != nil {
		service.logStorageLoadFailed(pluginID, scope, key, err)
		return nil, 0, false, err
	}
	conditions := []clause.Expression{clause.Eq{Column: "plugin_id", Value: pluginID}, clause.Eq{Column: "scope", Value: scope}, clause.Eq{Column: "key", Value: key}}
	var (
		result       any
		remainingTTL time.Duration
		found        bool
	)
	if err := service.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		storageRow, err := query.First[record.PluginStorage](ctx, transaction, conditions...)
		if err != nil {
			translated := db.Translate(err)
			if stdErrors.Is(translated, apierrors.ErrNotFound) {
				return nil
			}
			return translated
		}
		if _, err := query.Delete[record.PluginStorage](ctx, transaction, conditions...); err != nil {
			return db.Translate(err)
		}
		now := util.Now()
		if storageRow.ExpiresAt != nil {
			if !now.Before(*storageRow.ExpiresAt) {
				return nil
			}
			remainingTTL = storageRow.ExpiresAt.Sub(now)
		}
		value, err := storageValueFromBytes(storageRow.Value)
		if err != nil {
			return err
		}
		result = value
		found = true
		return nil
	}); err != nil {
		service.logStorageLoadFailed(pluginID, scope, key, err)
		return nil, 0, false, err
	}
	if !found {
		service.logStorageMissing(pluginID, scope, key)
		return nil, 0, false, nil
	}
	service.logStorageLoaded(pluginID, scope, key)
	return result, remainingTTL, true, nil
}

// DeleteStorageSQLite removes one plugin storage entry from both handles.
// Missing keys skip write transactions on both handles.
func (service *Service) DeleteStorageSQLite(ctx context.Context, pluginID string, scope string, key string) error {
	if err := requireStorageKey(scope, key); err != nil {
		service.logStorageRemoveFailed(pluginID, scope, key, err)
		return err
	}
	if err := service.requireHandle(); err != nil {
		service.logStorageRemoveFailed(pluginID, scope, key, err)
		return err
	}
	conditions := []clause.Expression{clause.Eq{Column: "plugin_id", Value: pluginID}, clause.Eq{Column: "scope", Value: scope}, clause.Eq{Column: "key", Value: key}}
	for _, handle := range []*gorm.DB{service.database, service.cache} {
		if _, err := query.First[record.PluginStorage](ctx, handle, conditions...); err != nil {
			translated := db.Translate(err)
			if stdErrors.Is(translated, apierrors.ErrNotFound) {
				continue
			}
			service.logStorageRemoveFailed(pluginID, scope, key, translated)
			return translated
		}
		if err := handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, err := query.Delete[record.PluginStorage](ctx, transaction, conditions...)
			return db.Translate(err)
		}); err != nil {
			service.logStorageRemoveFailed(pluginID, scope, key, err)
			return err
		}
	}
	service.logStorageRemoved(pluginID, scope, key)
	return nil
}

// DeletePluginStorageSQLite removes every storage entry for one plugin from
// both handles in one transaction each. Durable deletes cascade from the
// base row; this helper serves explicit storage resets plus the cache
// slice, which references the plugin softly.
func (service *Service) DeletePluginStorageSQLite(ctx context.Context, pluginID string) error {
	if err := service.requireHandle(); err != nil {
		return err
	}
	for _, handle := range []*gorm.DB{service.database, service.cache} {
		if err := handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, err := query.Delete[record.PluginStorage](ctx, transaction, clause.Eq{Column: "plugin_id", Value: pluginID})
			return db.Translate(err)
		}); err != nil {
			return err
		}
	}
	return nil
}

// PruneExpiredStorageSQLite removes every expired storage entry from the
// cache handle in one transaction and returns the removed count. The
// indexed expiry column drives the condition; null expiries live in the
// durable database and never match.
func (service *Service) PruneExpiredStorageSQLite(ctx context.Context) (int64, error) {
	if err := service.requireHandle(); err != nil {
		return 0, err
	}
	var removed int64
	if err := service.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		affected, err := query.Delete[record.PluginStorage](ctx, transaction, clause.Lt{Column: "expires_at", Value: util.Now()})
		if err != nil {
			return db.Translate(err)
		}
		removed = affected
		return nil
	}); err != nil {
		return 0, err
	}
	return removed, nil
}

func storageLogKeys(pluginID, scope, key, operation string) []any {
	return []any{"plugin_id", pluginID, "operation", operation, "scope", scope, "key", key}
}

func (service *Service) logStorageStored(pluginID, scope, key string, timeToLive time.Duration) {
	logger := service.getLogger()
	if logger == nil {
		return
	}
	arguments := append(storageLogKeys(pluginID, scope, key, "set"), "wait", int64(timeToLive/time.Second))
	logger.Debug("Plugin storage entry stored", arguments...)
}

func (service *Service) logStorageStoreFailed(pluginID, scope, key string, storeError error) {
	if storeError == nil {
		return
	}
	logger := service.getLogger()
	if logger == nil {
		return
	}
	arguments := append(storageLogKeys(pluginID, scope, key, "set"), "error", storeError.Error())
	logger.Error("Plugin storage entry store fails", arguments...)
}

func (service *Service) logStorageLoaded(pluginID, scope, key string) {
	logger := service.getLogger()
	if logger == nil {
		return
	}
	logger.Debug("Plugin storage entry loaded", storageLogKeys(pluginID, scope, key, "get")...)
}

func (service *Service) logStorageMissing(pluginID, scope, key string) {
	logger := service.getLogger()
	if logger == nil {
		return
	}
	logger.Debug("Plugin storage entry missing", storageLogKeys(pluginID, scope, key, "get")...)
}

func (service *Service) logStorageLoadFailed(pluginID, scope, key string, loadError error) {
	if loadError == nil {
		return
	}
	logger := service.getLogger()
	if logger == nil {
		return
	}
	arguments := append(storageLogKeys(pluginID, scope, key, "get"), "error", loadError.Error())
	logger.Error("Plugin storage entry load fails", arguments...)
}

func (service *Service) logStorageRemoved(pluginID, scope, key string) {
	logger := service.getLogger()
	if logger == nil {
		return
	}
	logger.Debug("Plugin storage entry removed", storageLogKeys(pluginID, scope, key, "delete")...)
}

func (service *Service) logStorageRemoveFailed(pluginID, scope, key string, removeError error) {
	if removeError == nil {
		return
	}
	logger := service.getLogger()
	if logger == nil {
		return
	}
	arguments := append(storageLogKeys(pluginID, scope, key, "delete"), "error", removeError.Error())
	logger.Error("Plugin storage entry remove fails", arguments...)
}
