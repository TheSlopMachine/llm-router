package statepool

import (
	"testing"
	"time"
)

type item struct {
	name   string
	closed *[]string
}

func (i item) Close() { *i.closed = append(*i.closed, i.name) }

type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func TestMostRecentlyUsedFirst(t *testing.T) {
	var closed []string
	pool := New[item](Options{MaximumIdle: 4})
	pool.Return("a", "p", item{"one", &closed}, 1)
	pool.Return("a", "p", item{"two", &closed}, 1)
	got, ok := pool.Acquire("a")
	if !ok || got.name != "two" {
		t.Fatalf("got %v, want two", got.name)
	}
	if _, ok := pool.Acquire("b"); ok {
		t.Fatal("empty bucket must miss")
	}
}

func TestIdleCapClosesExtraStates(t *testing.T) {
	var closed []string
	pool := New[item](Options{MaximumIdle: 1})
	pool.Return("a", "p", item{"one", &closed}, 1)
	pool.Return("a", "p", item{"two", &closed}, 1)
	if len(closed) != 1 || closed[0] != "two" {
		t.Fatalf("closed = %v", closed)
	}
}

func TestSweepKeepsTheWarmState(t *testing.T) {
	var closed []string
	now := &clock{at: time.Unix(1000, 0)}
	pool := New[item](Options{MaximumIdle: 4, IdleTimeout: time.Minute, Now: now.now,
		KeepWarm: func(bucket string) bool { return bucket == "warm" }})
	pool.Return("warm", "p", item{"w1", &closed}, 1)
	pool.Return("warm", "p", item{"w2", &closed}, 1)
	pool.Return("cold", "p", item{"c1", &closed}, 1)
	now.at = now.at.Add(2 * time.Minute)
	if count := pool.Sweep(); count != 2 {
		t.Fatalf("closed %d states: %v", count, closed)
	}
	got, ok := pool.Acquire("warm")
	if !ok || got.name != "w2" {
		t.Fatalf("warm state %v missing", got.name)
	}
}

func TestGroupBudgetClosesLeastRecentlyUsed(t *testing.T) {
	var closed []string
	now := &clock{at: time.Unix(1000, 0)}
	pool := New[item](Options{MaximumIdle: 8, GroupBudget: 10, Now: now.now})
	pool.Return("a", "p", item{"old", &closed}, 6)
	now.at = now.at.Add(time.Second)
	pool.Return("b", "p", item{"new", &closed}, 6)
	if len(closed) != 1 || closed[0] != "old" {
		t.Fatalf("closed = %v", closed)
	}
	pool.Return("c", "other", item{"elsewhere", &closed}, 9)
	if len(closed) != 1 {
		t.Fatalf("another group must not count: %v", closed)
	}
}

func TestDropClosesPrefix(t *testing.T) {
	var closed []string
	pool := New[item](Options{MaximumIdle: 4})
	pool.Return("plugin/a@1\x00x", "p", item{"x", &closed}, 1)
	pool.Return("plugin/b@1\x00y", "q", item{"y", &closed}, 1)
	pool.Drop("plugin/a@")
	if len(closed) != 1 || closed[0] != "x" {
		t.Fatalf("closed = %v", closed)
	}
}
