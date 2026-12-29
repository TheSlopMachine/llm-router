package luaplugin

import (
	"container/list"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// Cache and lock limits.
const (
	maxCacheBytes    = pluginspec.CacheBytes
	maxCacheTTL      = 90 * 24 * time.Hour
	maxLockTimeout   = 15 * time.Minute
	maxLockNameBytes = 256
)

var errLockTimeout = errors.New("the lock wait ran out of time")

// namedLocks are the ctx:lock locks of every plugin. A lock is a channel
// of capacity one, so waiters honor their context.
type namedLocks struct {
	mutex sync.Mutex
	locks map[string]*namedLock
}

type namedLock struct {
	channel chan struct{}
	users   int
}

func newNamedLocks() *namedLocks {
	return &namedLocks{locks: map[string]*namedLock{}}
}

// acquire waits up to timeout for the lock and returns its release.
func (locks *namedLocks) acquire(ctx context.Context, pluginID, name string, timeout time.Duration) (func(), error) {
	key := pluginID + "\x00" + name
	locks.mutex.Lock()
	lock, ok := locks.locks[key]
	if !ok {
		lock = &namedLock{channel: make(chan struct{}, 1)}
		locks.locks[key] = lock
	}
	lock.users++
	locks.mutex.Unlock()
	leave := func() {
		locks.mutex.Lock()
		lock.users--
		if lock.users == 0 {
			delete(locks.locks, key)
		}
		locks.mutex.Unlock()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case lock.channel <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-lock.channel
				leave()
			})
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	case <-timer.C:
		leave()
		return nil, errLockTimeout
	}
}

func (inv *invocation) lockError(err error) *luaerror.Error {
	if errors.Is(err, errLockTimeout) {
		return luaerror.New(luaerror.CodeTimeout, "the lock wait ran out of time")
	}
	if inv.ctx.Err() != nil && errors.Is(inv.ctx.Err(), context.DeadlineExceeded) {
		return luaerror.New(luaerror.CodeTimeout, "the call ran out of time")
	}
	return luaerror.Cancelled()
}

// luaLock serves ctx:lock(name, timeout, body).
func (inv *invocation) luaLock(L *lua.LState) int {
	name := L.CheckString(2)
	if name == "" || len(name) > maxLockNameBytes || strings.ContainsRune(name, 0) {
		L.ArgError(2, "the lock name must be 1 to 256 bytes without null bytes")
	}
	timeout, err := luavalue.DurationValue(L.Get(3))
	if err != nil || timeout <= 0 || timeout > maxLockTimeout {
		L.ArgError(3, "timeout must be a duration up to 15m")
	}
	body := L.CheckFunction(4)
	if inv.heldLocks[name] {
		L.RaiseError("ctx:lock: the lock %q is already held by this call", name)
	}
	release, err := inv.service.locks.acquire(inv.ctx, inv.record.ID, name, timeout)
	if err != nil {
		luaerror.Raise(L, inv.lockError(err))
	}
	inv.heldLocks[name] = true
	defer func() {
		delete(inv.heldLocks, name)
		release()
	}()
	top := L.GetTop()
	L.Push(body)
	inv.sb.runtime.RouterCall(L, 0, lua.MultRet)
	return L.GetTop() - top
}

// pluginCaches are the ctx.cache stores of every plugin. Values are kept
// encoded, because a Lua value belongs to one state.
type pluginCaches struct {
	mutex  sync.Mutex
	caches map[string]*pluginCache
	now    func() time.Time
}

type pluginCache struct {
	entries map[string]*list.Element
	order   *list.List
	bytes   int64
	pending map[string]*cacheComputation
}

type cacheEntry struct {
	key       string
	value     []byte
	expiresAt time.Time
}

type cacheComputation struct {
	done chan struct{}
}

func newPluginCaches(now func() time.Time) *pluginCaches {
	return &pluginCaches{caches: map[string]*pluginCache{}, now: now}
}

func (caches *pluginCaches) cacheOf(pluginID string) *pluginCache {
	cache, ok := caches.caches[pluginID]
	if !ok {
		cache = &pluginCache{entries: map[string]*list.Element{}, order: list.New(), pending: map[string]*cacheComputation{}}
		caches.caches[pluginID] = cache
	}
	return cache
}

// lookup returns a live value, or the computation to wait for, or neither
// when the caller must compute: then it registers the caller's computation.
func (caches *pluginCaches) lookup(pluginID, key string) ([]byte, *cacheComputation, *cacheComputation) {
	caches.mutex.Lock()
	defer caches.mutex.Unlock()
	cache := caches.cacheOf(pluginID)
	if element, ok := cache.entries[key]; ok {
		entry := element.Value.(*cacheEntry)
		if caches.now().Before(entry.expiresAt) {
			cache.order.MoveToFront(element)
			return entry.value, nil, nil
		}
		cache.remove(element)
	}
	if computation, ok := cache.pending[key]; ok {
		return nil, computation, nil
	}
	computation := &cacheComputation{done: make(chan struct{})}
	cache.pending[key] = computation
	return nil, nil, computation
}

// finish stores the result of a computation, when there is one, and wakes
// the waiters.
func (caches *pluginCaches) finish(pluginID, key string, computation *cacheComputation, value []byte, ttl time.Duration) {
	caches.mutex.Lock()
	defer caches.mutex.Unlock()
	cache, ok := caches.caches[pluginID]
	if !ok {
		// drop already removed the store. Recreating it would pin values
		// of a plugin that is gone. Waiters still need the wake.
		close(computation.done)
		return
	}
	if cache.pending[key] == computation {
		delete(cache.pending, key)
	}
	close(computation.done)
	if value == nil || int64(len(value)) > maxCacheBytes {
		return
	}
	if element, ok := cache.entries[key]; ok {
		cache.remove(element)
	}
	entry := &cacheEntry{key: key, value: value, expiresAt: caches.now().Add(ttl)}
	cache.entries[key] = cache.order.PushFront(entry)
	cache.bytes += int64(len(value) + len(key))
	for cache.bytes > maxCacheBytes {
		cache.remove(cache.order.Back())
	}
}

func (cache *pluginCache) remove(element *list.Element) {
	entry := element.Value.(*cacheEntry)
	cache.order.Remove(element)
	delete(cache.entries, entry.key)
	cache.bytes -= int64(len(entry.value) + len(entry.key))
}

func (caches *pluginCaches) forget(pluginID, key string) {
	caches.mutex.Lock()
	defer caches.mutex.Unlock()
	cache, ok := caches.caches[pluginID]
	if !ok {
		return
	}
	if element, ok := cache.entries[key]; ok {
		cache.remove(element)
	}
}

// drop removes the cache of a plugin, on update and removal.
func (caches *pluginCaches) drop(pluginID string) {
	caches.mutex.Lock()
	defer caches.mutex.Unlock()
	delete(caches.caches, pluginID)
}

// dropAll clears every in-memory plugin cache.
func (caches *pluginCaches) dropAll() {
	caches.mutex.Lock()
	defer caches.mutex.Unlock()
	caches.caches = map[string]*pluginCache{}
}

// cacheValue builds ctx.cache.
func (inv *invocation) cacheValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	pluginID := inv.record.ID
	caches := inv.service.caches
	table.RawSetString("remember", L.NewFunction(func(L *lua.LState) int {
		key := L.CheckString(2)
		if key == "" || len(key) > maxStorageName {
			L.ArgError(2, "the cache key must be 1 to 256 bytes")
		}
		ttl, err := luavalue.DurationValue(L.Get(3))
		if err != nil || ttl <= 0 || ttl > maxCacheTTL {
			L.ArgError(3, "ttl must be a duration up to 90d")
		}
		compute := L.CheckFunction(4)
		for {
			value, wait, own := caches.lookup(pluginID, key)
			if value != nil {
				L.CheckAllocation(int64(len(value)) * 2)
				decoded, err := luavalue.Decode(L, value)
				if err != nil {
					L.RaiseError("ctx.cache:remember: a cached value is not valid JSON: %s", err.Error())
				}
				L.Push(decoded)
				return 1
			}
			if wait != nil {
				select {
				case <-wait.done:
					continue
				case <-inv.ctx.Done():
					luaerror.Raise(L, inv.lockError(inv.ctx.Err()))
				}
			}
			// A raising compute still wakes the waiters, which then compute
			// themselves.
			completed := false
			defer func() {
				if !completed {
					caches.finish(pluginID, key, own, nil, ttl)
				}
			}()
			L.Push(compute)
			inv.sb.runtime.RouterCall(L, 0, 1)
			result := L.Get(-1)
			L.Pop(1)
			var stored []byte
			if result != lua.LNil {
				encoded, err := luavalue.Encode(result, luavalue.EncodeOptions{})
				if err != nil {
					L.RaiseError("ctx.cache:remember: the value is not JSON-compatible: %s", err.Error())
				}
				stored = encoded
			}
			completed = true
			caches.finish(pluginID, key, own, stored, ttl)
			L.Push(result)
			return 1
		}
	}))
	table.RawSetString("forget", L.NewFunction(func(L *lua.LState) int {
		caches.forget(pluginID, L.CheckString(2))
		return 0
	}))
	return luavalue.Freeze(L, table, "ctx.cache")
}
