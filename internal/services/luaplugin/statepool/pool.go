// Package statepool keeps idle Lua states per bucket.
//
// Acquire takes the most recently returned state. States idle longer than
// the idle timeout close, except the newest state of a bucket the caller
// keeps warm. A bucket keeps at most MaximumIdle states, and the idle
// states of one group (a plugin) keep at most GroupBudget bytes together:
// over it, the least recently used idle states of the group close first.
// The pool never limits how many states are in use.
package statepool

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Item is one pooled state.
type Item interface {
	Close()
}

// Options configure a pool.
type Options struct {
	MaximumIdle int
	IdleTimeout time.Duration
	GroupBudget int64
	// KeepWarm reports whether the newest idle state of bucket survives the
	// idle timeout.
	KeepWarm func(bucket string) bool
	Now      func() time.Time
}

type idleEntry[T Item] struct {
	item     T
	bucket   string
	group    string
	size     int64
	returned time.Time
}

// Pool keeps idle states.
type Pool[T Item] struct {
	mutex   sync.Mutex
	options Options
	buckets map[string][]*idleEntry[T]
}

// New builds an empty pool.
func New[T Item](options Options) *Pool[T] {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.MaximumIdle < 0 {
		options.MaximumIdle = 0
	}
	return &Pool[T]{options: options, buckets: map[string][]*idleEntry[T]{}}
}

// SetOptions replaces the options. Existing idle states follow the new
// rules at the next return or sweep.
func (pool *Pool[T]) SetOptions(options Options) {
	pool.mutex.Lock()
	defer pool.mutex.Unlock()
	if options.Now == nil {
		options.Now = time.Now
	}
	pool.options = options
}

// Acquire takes the most recently returned idle state of bucket.
func (pool *Pool[T]) Acquire(bucket string) (T, bool) {
	pool.mutex.Lock()
	defer pool.mutex.Unlock()
	entries := pool.buckets[bucket]
	if len(entries) == 0 {
		var zero T
		return zero, false
	}
	last := entries[len(entries)-1]
	pool.buckets[bucket] = entries[:len(entries)-1]
	if len(pool.buckets[bucket]) == 0 {
		delete(pool.buckets, bucket)
	}
	return last.item, true
}

// Return stores an idle state of size bytes. It closes the state when the
// bucket is full, and closes the oldest idle states of the group while the
// group is over its budget.
func (pool *Pool[T]) Return(bucket, group string, item T, size int64) {
	pool.mutex.Lock()
	if pool.options.MaximumIdle == 0 || len(pool.buckets[bucket]) >= pool.options.MaximumIdle {
		pool.mutex.Unlock()
		item.Close()
		return
	}
	pool.buckets[bucket] = append(pool.buckets[bucket], &idleEntry[T]{
		item: item, bucket: bucket, group: group, size: size, returned: pool.options.Now(),
	})
	closing := pool.trimGroupLocked(group)
	pool.mutex.Unlock()
	for _, closed := range closing {
		closed.Close()
	}
}

func (pool *Pool[T]) trimGroupLocked(group string) []T {
	if pool.options.GroupBudget <= 0 {
		return nil
	}
	var entries []*idleEntry[T]
	var total int64
	for _, bucket := range pool.buckets {
		for _, entry := range bucket {
			if entry.group == group {
				entries = append(entries, entry)
				total += entry.size
			}
		}
	}
	if total <= pool.options.GroupBudget {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].returned.Before(entries[j].returned) })
	var closing []T
	for _, entry := range entries {
		if total <= pool.options.GroupBudget {
			break
		}
		pool.removeLocked(entry)
		closing = append(closing, entry.item)
		total -= entry.size
	}
	return closing
}

func (pool *Pool[T]) removeLocked(target *idleEntry[T]) {
	entries := pool.buckets[target.bucket]
	for i, entry := range entries {
		if entry == target {
			pool.buckets[target.bucket] = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	if len(pool.buckets[target.bucket]) == 0 {
		delete(pool.buckets, target.bucket)
	}
}

// Sweep closes the states idle past the timeout and returns how many. The
// newest idle state of a warm bucket stays.
func (pool *Pool[T]) Sweep() int {
	var closing []T
	pool.mutex.Lock()
	if pool.options.IdleTimeout > 0 {
		cutoff := pool.options.Now().Add(-pool.options.IdleTimeout)
		for bucket, entries := range pool.buckets {
			warm := pool.options.KeepWarm != nil && pool.options.KeepWarm(bucket)
			kept := make([]*idleEntry[T], 0, len(entries))
			for i, entry := range entries {
				newest := i == len(entries)-1
				if entry.returned.Before(cutoff) && !(warm && newest) {
					closing = append(closing, entry.item)
					continue
				}
				kept = append(kept, entry)
			}
			if len(kept) == 0 {
				delete(pool.buckets, bucket)
			} else {
				pool.buckets[bucket] = kept
			}
		}
	}
	pool.mutex.Unlock()
	for _, item := range closing {
		item.Close()
	}
	return len(closing)
}

// Drop closes every idle state of the buckets that start with prefix.
func (pool *Pool[T]) Drop(prefix string) {
	var closing []T
	pool.mutex.Lock()
	for bucket, entries := range pool.buckets {
		if !strings.HasPrefix(bucket, prefix) {
			continue
		}
		for _, entry := range entries {
			closing = append(closing, entry.item)
		}
		delete(pool.buckets, bucket)
	}
	pool.mutex.Unlock()
	for _, item := range closing {
		item.Close()
	}
}
