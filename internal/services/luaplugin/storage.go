package luaplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Storage limits.
const (
	maxStorageTTL      = pluginspec.StorageTTL
	maxStorageName     = pluginspec.StorageNameBytes
	maxStorageValue    = pluginspec.StorageValueBytes
	maxStorageListPage = 1000
)

// storageEntry is one stored value read back.
type storageEntry struct {
	Key       string
	Value     []byte
	ExpiresAt *time.Time
}

func checkStorageName(kind, name string) error {
	if name == "" || len(name) > maxStorageName {
		return fmt.Errorf("storage %s must be 1 to %d bytes", kind, maxStorageName)
	}
	return nil
}

func storageConditions(pluginID, namespace, key string) []clause.Expression {
	return []clause.Expression{
		clause.Eq{Column: "plugin_id", Value: pluginID},
		clause.Eq{Column: "scope", Value: namespace},
		clause.Eq{Column: "key", Value: key},
	}
}

func (service *Service) requireStorageHandles() error {
	if service.database == nil || service.cache == nil {
		return errors.New("plugin storage is not configured")
	}
	return nil
}

// readStorage returns one live entry, or nil. The durable database answers
// first; the cache file answers with the expiry check.
func (service *Service) readStorage(ctx context.Context, pluginID, namespace, key string) (*storageEntry, error) {
	if err := service.requireStorageHandles(); err != nil {
		return nil, err
	}
	conditions := storageConditions(pluginID, namespace, key)
	row, err := query.First[record.PluginStorage](ctx, service.database, conditions...)
	if err == nil {
		return &storageEntry{Key: key, Value: row.Value}, nil
	}
	if translated := db.Translate(err); !errors.Is(translated, apierrors.ErrNotFound) {
		return nil, translated
	}
	row, err = query.First[record.PluginStorage](ctx, service.cache, conditions...)
	if err != nil {
		if translated := db.Translate(err); !errors.Is(translated, apierrors.ErrNotFound) {
			return nil, translated
		}
		return nil, nil
	}
	if row.ExpiresAt != nil && !service.clock().Now().Before(*row.ExpiresAt) {
		return nil, nil
	}
	return &storageEntry{Key: key, Value: row.Value, ExpiresAt: row.ExpiresAt}, nil
}

// writeStorage stores one entry. Entries with a ttl live in the cache file
// and durable entries in the database. The write lands first and the other
// handle loses the key after, so an interrupted write leaves a duplicate
// instead of a loss.
func (service *Service) writeStorage(ctx context.Context, pluginID, namespace, key string, value []byte, ttl time.Duration) error {
	if err := service.requireStorageHandles(); err != nil {
		return err
	}
	if ttl < 0 || ttl > maxStorageTTL {
		return errors.New("storage ttl must be from 0 to 90 days")
	}
	if len(value) > maxStorageValue {
		return fmt.Errorf("storage value is %d bytes, more than 1 MiB", len(value))
	}
	row := record.PluginStorage{PluginID: pluginID, Scope: namespace, Key: key, Value: value}
	target, other := service.database, service.cache
	if ttl > 0 {
		expiry := service.clock().Now().Add(ttl).UTC()
		row.ExpiresAt = &expiry
		target, other = other, target
	}
	if err := target.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		rows := []record.PluginStorage{row}
		return db.Translate(query.CreateInBatches(ctx, transaction, &rows, 1, clause.OnConflict{
			Columns:   []clause.Column{{Name: "plugin_id"}, {Name: "scope"}, {Name: "key"}},
			UpdateAll: true,
		}))
	}); err != nil {
		return err
	}
	return service.removeFrom(ctx, other, storageConditions(pluginID, namespace, key))
}

func (service *Service) removeFrom(ctx context.Context, handle *gorm.DB, conditions []clause.Expression) error {
	if _, err := query.First[record.PluginStorage](ctx, handle, conditions...); err != nil {
		if translated := db.Translate(err); !errors.Is(translated, apierrors.ErrNotFound) {
			return translated
		}
		return nil
	}
	return handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		_, err := query.Delete[record.PluginStorage](ctx, transaction, conditions...)
		return db.Translate(err)
	})
}

func (service *Service) deleteStorage(ctx context.Context, pluginID, namespace, key string) error {
	if err := service.requireStorageHandles(); err != nil {
		return err
	}
	conditions := storageConditions(pluginID, namespace, key)
	for _, handle := range []*gorm.DB{service.database, service.cache} {
		if err := service.removeFrom(ctx, handle, conditions); err != nil {
			return err
		}
	}
	return nil
}

func (service *Service) clearStorage(ctx context.Context, pluginID, namespace string) error {
	if err := service.requireStorageHandles(); err != nil {
		return err
	}
	for _, handle := range []*gorm.DB{service.database, service.cache} {
		if err := handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
			_, err := query.Delete[record.PluginStorage](ctx, transaction,
				clause.Eq{Column: "plugin_id", Value: pluginID}, clause.Eq{Column: "scope", Value: namespace})
			return db.Translate(err)
		}); err != nil {
			return err
		}
	}
	return nil
}

// listStorage returns live entries whose key starts with prefix and sorts
// after cursor, in key order, at most limit.
func (service *Service) listStorage(ctx context.Context, pluginID, namespace, prefix, cursor string, limit int) ([]storageEntry, error) {
	if err := service.requireStorageHandles(); err != nil {
		return nil, err
	}
	conditions := []clause.Expression{
		clause.Eq{Column: "plugin_id", Value: pluginID},
		clause.Eq{Column: "scope", Value: namespace},
	}
	if prefix != "" {
		conditions = append(conditions, clause.Gte{Column: "key", Value: prefix}, clause.Lt{Column: "key", Value: prefix + "\xff\xff\xff\xff"})
	}
	if cursor != "" {
		conditions = append(conditions, clause.Gt{Column: "key", Value: cursor})
	}
	fetch := limit + 1
	conditions = append(conditions,
		clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "key"}}}},
		clause.Limit{Limit: &fetch})
	now := service.clock().Now()
	merged := map[string]storageEntry{}
	for index, handle := range []*gorm.DB{service.database, service.cache} {
		rows, err := query.Find[record.PluginStorage](ctx, handle, conditions...)
		if err != nil {
			return nil, db.Translate(err)
		}
		for _, row := range rows {
			if row.ExpiresAt != nil && !now.Before(*row.ExpiresAt) {
				continue
			}
			if _, durable := merged[row.Key]; durable && index > 0 {
				continue
			}
			merged[row.Key] = storageEntry{Key: row.Key, Value: row.Value, ExpiresAt: row.ExpiresAt}
		}
	}
	entries := make([]storageEntry, 0, len(merged))
	for _, entry := range merged {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
	return entries, nil
}

// GetStorageSQLite returns one decoded storage value, or nil.
func (service *Service) GetStorageSQLite(ctx context.Context, pluginID, namespace, key string) (any, error) {
	entry, err := service.readStorage(ctx, pluginID, namespace, key)
	if err != nil || entry == nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(entry.Value, &value); err != nil {
		return nil, fmt.Errorf("decode storage value: %w", err)
	}
	return value, nil
}

// SetStorageSQLite stores one value as JSON. A zero timeToLive stores it
// durably.
func (service *Service) SetStorageSQLite(ctx context.Context, pluginID, namespace, key string, value any, timeToLive time.Duration) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode storage value: %w", err)
	}
	return service.writeStorage(ctx, pluginID, namespace, key, encoded, timeToLive)
}

// TakeStorageSQLite reads one value and removes it. It returns the time the
// value had left; durable values report zero.
func (service *Service) TakeStorageSQLite(ctx context.Context, pluginID, namespace, key string) (any, time.Duration, bool, error) {
	entry, err := service.readStorage(ctx, pluginID, namespace, key)
	if err != nil || entry == nil {
		return nil, 0, false, err
	}
	if err := service.deleteStorage(ctx, pluginID, namespace, key); err != nil {
		return nil, 0, false, err
	}
	var value any
	if err := json.Unmarshal(entry.Value, &value); err != nil {
		return nil, 0, false, fmt.Errorf("decode storage value: %w", err)
	}
	var remaining time.Duration
	if entry.ExpiresAt != nil {
		remaining = entry.ExpiresAt.Sub(service.clock().Now())
	}
	return value, remaining, true, nil
}

// DeletePluginStorageSQLite removes every storage entry of one plugin.
func (service *Service) DeletePluginStorageSQLite(ctx context.Context, pluginID string) error {
	if err := service.requireStorageHandles(); err != nil {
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

// PruneExpiredStorageSQLite removes expired entries from the cache file and
// returns how many it removed.
func (service *Service) PruneExpiredStorageSQLite(ctx context.Context) (int64, error) {
	if err := service.requireStorageHandles(); err != nil {
		return 0, err
	}
	var removed int64
	err := service.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		affected, err := query.Delete[record.PluginStorage](ctx, transaction, clause.Lt{Column: "expires_at", Value: service.clock().Now()})
		removed = affected
		return db.Translate(err)
	})
	return removed, err
}

// ClearCache clears ephemeral plugin caches: in-memory ctx.cache entries,
// cached provider catalog metadata, and TTL storage rows in cache.db.
// Durable plugin storage in the primary database is untouched.
func (service *Service) ClearCache(ctx context.Context) error {
	if service.caches != nil {
		service.caches.dropAll()
	}
	if service.catalogs != nil {
		service.catalogs.mutex.Lock()
		service.catalogs.providers = map[string]providerCatalog{}
		service.catalogs.mutex.Unlock()
	}
	if service.cache == nil {
		return nil
	}
	return service.cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		everything := transaction.Session(&gorm.Session{AllowGlobalUpdate: true})
		if err := everything.Delete(&record.PluginCatalog{}).Error; err != nil {
			return db.Translate(err)
		}
		if err := everything.Delete(&record.PluginStorage{}).Error; err != nil {
			return db.Translate(err)
		}
		return nil
	})
}

// luaStorage serves ctx.storage(namespace).
func (inv *invocation) luaStorage(L *lua.LState) int {
	// ctx.storage(namespace) is a plain function, never a method.
	namespace := L.CheckString(1)
	if err := checkStorageName("namespace", namespace); err != nil {
		L.ArgError(1, err.Error())
	}
	store := L.NewTable()
	pluginID := inv.record.ID
	service := inv.service
	fail := func(L *lua.LState, operation string, err error) {
		if inv.ctx.Err() != nil {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		L.RaiseError("store:%s: %s", operation, err.Error())
	}
	checkKey := func(L *lua.LState, operation string) string {
		key := L.CheckString(2)
		if err := checkStorageName("key", key); err != nil {
			L.RaiseError("store:%s: %s", operation, err.Error())
		}
		return key
	}
	ttlArgument := func(L *lua.LState, index int, operation string) time.Duration {
		value := L.Get(index)
		if value == lua.LNil {
			return 0
		}
		ttl, err := luavalue.DurationValue(value)
		if err != nil || ttl <= 0 || ttl > maxStorageTTL {
			L.RaiseError("store:%s: ttl must be a duration up to 90d", operation)
		}
		return ttl
	}
	encode := func(L *lua.LState, operation string, value lua.LValue) []byte {
		encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
		if err != nil {
			L.RaiseError("store:%s: the value is not JSON-compatible: %s", operation, err.Error())
		}
		if len(encoded) > maxStorageValue {
			L.RaiseError("store:%s: the value is %d bytes, more than 1 MiB", operation, len(encoded))
		}
		return encoded
	}
	decode := func(L *lua.LState, data []byte) lua.LValue {
		L.CheckAllocation(int64(len(data)) * 2)
		value, err := luavalue.Decode(L, data)
		if err != nil {
			L.RaiseError("store: a stored value is not valid JSON: %s", err.Error())
		}
		return value
	}
	method := func(name string, function lua.LGFunction) {
		store.RawSetString(name, L.NewFunction(function))
	}
	method("get", func(L *lua.LState) int {
		key := checkKey(L, "get")
		entry, err := service.readStorage(inv.ctx, pluginID, namespace, key)
		if err != nil {
			fail(L, "get", err)
		}
		if entry == nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(decode(L, entry.Value))
		return 1
	})
	method("set", func(L *lua.LState) int {
		key := checkKey(L, "set")
		encoded := encode(L, "set", L.Get(3))
		ttl := ttlArgument(L, 4, "set")
		unlock := inv.lockStorageKey(L, namespace, key, "set")
		defer unlock()
		if err := service.writeStorage(inv.ctx, pluginID, namespace, key, encoded, ttl); err != nil {
			fail(L, "set", err)
		}
		return 0
	})
	method("delete", func(L *lua.LState) int {
		key := checkKey(L, "delete")
		unlock := inv.lockStorageKey(L, namespace, key, "delete")
		defer unlock()
		if err := service.deleteStorage(inv.ctx, pluginID, namespace, key); err != nil {
			fail(L, "delete", err)
		}
		return 0
	})
	method("update", func(L *lua.LState) int {
		key := checkKey(L, "update")
		function := L.CheckFunction(3)
		unlock := inv.lockStorageKey(L, namespace, key, "update")
		defer unlock()
		entry, err := service.readStorage(inv.ctx, pluginID, namespace, key)
		if err != nil {
			fail(L, "update", err)
		}
		old := lua.LValue(lua.LNil)
		if entry != nil {
			old = decode(L, entry.Value)
		}
		L.Push(function)
		L.Push(old)
		inv.sb.runtime.RouterCall(L, 1, 2)
		updated, ttlValue := L.Get(-2), L.Get(-1)
		L.Pop(2)
		if updated == lua.LNil {
			if err := service.deleteStorage(inv.ctx, pluginID, namespace, key); err != nil {
				fail(L, "update", err)
			}
			L.Push(lua.LNil)
			return 1
		}
		L.Push(ttlValue)
		ttl := ttlArgument(L, L.GetTop(), "update")
		L.Pop(1)
		if err := service.writeStorage(inv.ctx, pluginID, namespace, key, encode(L, "update", updated), ttl); err != nil {
			fail(L, "update", err)
		}
		L.Push(updated)
		return 1
	})
	method("increment", func(L *lua.LState) int {
		key := checkKey(L, "increment")
		by := float64(L.OptNumber(3, 1))
		ttl := ttlArgument(L, 4, "increment")
		unlock := inv.lockStorageKey(L, namespace, key, "increment")
		defer unlock()
		entry, err := service.readStorage(inv.ctx, pluginID, namespace, key)
		if err != nil {
			fail(L, "increment", err)
		}
		current := 0.0
		if entry != nil {
			if err := json.Unmarshal(entry.Value, &current); err != nil {
				L.RaiseError("store:increment: the stored value of %q is not a number", key)
			}
			if ttl == 0 && entry.ExpiresAt != nil {
				ttl = entry.ExpiresAt.Sub(service.clock().Now())
				if ttl <= 0 {
					ttl = time.Second
				}
			}
		}
		current += by
		encoded, err := luavalue.Encode(lua.LNumber(current), luavalue.EncodeOptions{})
		if err != nil {
			fail(L, "increment", err)
		}
		if err := service.writeStorage(inv.ctx, pluginID, namespace, key, encoded, ttl); err != nil {
			fail(L, "increment", err)
		}
		L.Push(lua.LNumber(current))
		return 1
	})
	method("list", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "store:list", "prefix", "limit", "cursor")
		limit := options.Integer("limit", maxStorageListPage, 1, maxStorageListPage)
		entries, err := service.listStorage(inv.ctx, pluginID, namespace, options.String("prefix", ""), options.String("cursor", ""), limit)
		if err != nil {
			fail(L, "list", err)
		}
		result := L.NewTable()
		items := L.NewTable()
		for index, entry := range entries {
			if index == limit {
				result.RawSetString("cursor", lua.LString(entries[limit-1].Key))
				break
			}
			item := L.NewTable()
			item.RawSetString("key", lua.LString(entry.Key))
			item.RawSetString("value", decode(L, entry.Value))
			items.Append(item)
		}
		result.RawSetString("items", items)
		L.Push(result)
		return 1
	})
	method("clear", func(L *lua.LState) int {
		if err := service.clearStorage(inv.ctx, pluginID, namespace); err != nil {
			fail(L, "clear", err)
		}
		return 0
	})
	L.Push(luavalue.Freeze(L, store, "store "+namespace))
	return 1
}

// lockStorageKey serializes writes of one key across calls, so update and
// increment are atomic. A nested write of the same key in one call raises
// instead of waiting on itself.
func (inv *invocation) lockStorageKey(L *lua.LState, namespace, key, operation string) func() {
	name := "\x00storage\x00" + namespace + "\x00" + key
	if inv.heldLocks[name] {
		L.RaiseError("store:%s: the key %q is in an update of this call", operation, key)
	}
	release, err := inv.service.locks.acquire(inv.ctx, inv.record.ID, name, requestTimeout)
	if err != nil {
		luaerror.Raise(L, inv.lockError(err))
	}
	inv.heldLocks[name] = true
	return func() {
		delete(inv.heldLocks, name)
		release()
	}
}
