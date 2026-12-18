package performance

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
)

func TestBreakdownOtherNeverNegative(t *testing.T) {
	if got := breakdown(100, 30, 10, 5); got.Other != 15 {
		t.Fatalf("other = %v, want 15", got.Other)
	}
	if got := breakdown(100, 10, 8, 5); got.Other != 0 {
		t.Fatalf("skewed other = %v, want 0", got.Other)
	}
}

// Docker on this machine: container use moves out of Other into Docker.
// CPU converts from the Docker host's CPUs to the router host's.
func TestRouterHostWithLocalDocker(t *testing.T) {
	hostCPUs := float64(runtime.NumCPU())
	usage := dockerhost.Usage{
		OnThisMachine: true,
		CPUCount:      int(hostCPUs),
		Containers:    []dockerhost.ContainerUsage{{CPUPercent: 4, MemoryBytes: 300}, {CPUPercent: 1, MemoryBytes: 200}},
	}
	sample := routerSample{
		cpuBusy: 40, routerCPU: 2,
		memoryTotal: 4000, memoryUsed: 2000, routerMemory: 100,
		storage: breakdown(10000, 6000, 50, 0),
	}
	host := sample.host(localShare(usage, &dockerhost.StorageUsage{TotalBytes: 1000}))
	want := Host{
		Role:      HostRouter,
		HasDocker: true,
		CPU:       Breakdown{Total: 100, Router: 2, Docker: 5, Other: 33},
		Memory:    Breakdown{Total: 4000, Router: 100, Docker: 500, Other: 1400},
		Storage:   Breakdown{Total: 10000, Router: 50, Docker: 1000, Other: 4950},
	}
	if host != want {
		t.Fatalf("host %+v, want %+v", host, want)
	}
}

// With Docker on another machine, or none, the router host lists no Docker part.
func TestRouterHostWithoutLocalDocker(t *testing.T) {
	sample := routerSample{cpuBusy: 40, routerCPU: 2, memoryTotal: 4000, memoryUsed: 2000, routerMemory: 100, storage: breakdown(10000, 6000, 50, 0)}
	if host := sample.host(nil); host.HasDocker {
		t.Fatalf("host %+v, want HasDocker false", host)
	}
}

// A Docker host on another machine: CPU busy time comes from the change
// between two readings.
func TestDockerHostFromCounters(t *testing.T) {
	usage := dockerhost.Usage{Containers: []dockerhost.ContainerUsage{{CPUPercent: 10, MemoryBytes: 1 << 20}}}
	previous := dockergateway.HostStats{CPUBusy: 100, CPUTotal: 1000}
	current := dockergateway.HostStats{CPUBusy: 150, CPUTotal: 1200, MemoryTotal: 8 << 20, MemoryAvailable: 4 << 20, StorageTotal: 1000, StorageFree: 400}
	host := dockerHost(usage, current, &previous, &dockerhost.StorageUsage{TotalBytes: 100})
	want := Host{
		Role:      HostDocker,
		HasDocker: true,
		CPU:       Breakdown{Total: 100, Docker: 10, Other: 15},
		Memory:    Breakdown{Total: 8 << 20, Docker: 1 << 20, Other: 3 << 20},
		Storage:   Breakdown{Total: 1000, Docker: 100, Other: 500},
	}
	if host != want {
		t.Fatalf("host %+v, want %+v", host, want)
	}
}

// A container's storage is its writable layer plus its volumes. Rows sort
// by plugin name, then key. A missing name falls back to the plugin ID.
func TestContainerRows(t *testing.T) {
	usage := dockerhost.Usage{Containers: []dockerhost.ContainerUsage{
		{ID: "b", PluginID: "author/beta", Role: "container", Key: "web", Volumes: []string{"data"}},
		{ID: "a", PluginID: "author/alpha", Role: "gateway"},
	}}
	storage := &dockerhost.StorageUsage{LayerBytes: map[string]int64{"b": 10}, VolumeBytes: map[string]int64{"data": 5}}
	rows := containers(usage, storage, map[string]string{"author/beta": "Beta"})
	if len(rows) != 2 || rows[0].PluginName != "Beta" || rows[1].PluginName != "author/alpha" {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].StorageBytes != 15 {
		t.Fatalf("storage %v, want 15", rows[0].StorageBytes)
	}
}

// A read of the running sampler answers at once, even with a canceled
// context. A read that restarts the sampler answers at once with the sample
// from before the stop, marked stale, and later reads return the new sample.
func TestSnapshotServesLastSampleAsStaleWhileNewRunSamples(t *testing.T) {
	service := newTestService(t)
	first, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if first.Stale {
		t.Fatal("the first sample is never stale")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Snapshot(canceled); err != nil {
		t.Fatalf("read of running sampler with canceled context: %v", err)
	}
	service.Stop()
	waitUntilStopped(t, service)
	// Mark the sample from before the stop. Comparing sample times instead
	// fails on clocks too coarse to tell two quick samples apart.
	const marker = "sample from before the stop"
	service.mu.Lock()
	service.snapshot.Containers = []Container{{PluginID: marker}}
	service.mu.Unlock()

	stale, err := service.Snapshot(canceled)
	if err != nil {
		t.Fatalf("read after stop: %v", err)
	}
	if !stale.Stale || len(stale.Containers) != 1 || stale.Containers[0].PluginID != marker {
		t.Fatalf("read after stop is not the marked sample from before the stop: %+v", stale)
	}
	fresh := waitUntilFresh(t, service)
	if len(fresh.Containers) != 0 {
		t.Fatalf("fresh sample still holds the sample from before the stop: %+v", fresh)
	}
}

// A sample that reports a Docker fault may show a state that has passed,
// for example Docker not up yet: a restarted sampler never serves it.
func TestSnapshotNeverServesDockerFaultAsStale(t *testing.T) {
	service := newTestService(t)
	if _, err := service.Snapshot(context.Background()); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	service.Stop()
	waitUntilStopped(t, service)
	const fault = "docker is not up yet"
	service.mu.Lock()
	service.snapshot.DockerError = fault
	service.mu.Unlock()

	again, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("read after stop: %v", err)
	}
	if again.Stale || again.DockerError == fault {
		t.Fatalf("read after stop served the sample with a Docker fault: %+v", again)
	}
}

// A new run whose first sample fails answers with that failure. The stale
// sample is served only until then.
func TestFailedFirstSampleOfNewRunIsReturned(t *testing.T) {
	service := newTestService(t)
	if _, err := service.Snapshot(context.Background()); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	service.Stop()
	waitUntilStopped(t, service)
	// The first sample of a run reads the database volume, which fails here.
	service.options.DatabasePaths = []string{filepath.Join(t.TempDir(), "missing", "router.db")}

	stale, err := service.Snapshot(context.Background())
	if err != nil || !stale.Stale {
		t.Fatalf("read after stop: stale %v, error %v, want a stale sample", stale.Stale, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		snapshot, err := service.Snapshot(context.Background())
		if err != nil {
			return
		}
		if !snapshot.Stale {
			t.Fatalf("failed run answered with a sample: %+v", snapshot)
		}
		if time.Now().After(deadline) {
			t.Fatal("stale sample served after the new run failed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// With a disk reading from the previous run, the first sample of a new run
// skips the slow disk read. The next tick reads it.
func TestFirstSampleOfNewRunDefersDockerStorage(t *testing.T) {
	service := newTestService(t)
	if _, err := service.Snapshot(context.Background()); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	service.Stop()
	waitUntilStopped(t, service)
	service.dockerStorage = &dockerhost.StorageUsage{}
	if _, err := service.Snapshot(context.Background()); err != nil {
		t.Fatalf("read after stop: %v", err)
	}
	waitUntilFresh(t, service)
	service.mu.Lock()
	defer service.mu.Unlock()
	if !service.storageAt.IsZero() {
		t.Fatalf("first sample of the new run read the disk at %v", service.storageAt)
	}
}

func waitUntilFresh(t *testing.T, service *Service) Snapshot {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		snapshot, err := service.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("read while waiting for the fresh sample: %v", err)
		}
		if !snapshot.Stale {
			return snapshot
		}
		if time.Now().After(deadline) {
			t.Fatal("sample still stale after 10 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A sample cut short by Stop is not published: Docker calls failing with
// the cancellation would show as a Docker fault.
func TestStoppedSampleIsNotPublished(t *testing.T) {
	service := newTestService(t)
	if _, err := service.Snapshot(context.Background()); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	// sampleOnce owns the sampler state: the sampler goroutine must be gone.
	service.Stop()
	waitUntilStopped(t, service)
	const published = "published sample"
	service.mu.Lock()
	service.snapshot.DockerError = published
	service.mu.Unlock()

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	service.sampleOnce(stopped)

	service.mu.Lock()
	defer service.mu.Unlock()
	if service.snapshot.DockerError != published {
		t.Fatalf("a sample cut short by Stop replaced the published sample: %+v", service.snapshot)
	}
	if !errors.Is(service.failure, context.Canceled) {
		t.Fatalf("failure %v, want context.Canceled", service.failure)
	}
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	service, err := New(Options{DatabasePaths: []string{filepath.Join(t.TempDir(), "router.db")}})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Stop)
	return service
}

func waitUntilStopped(t *testing.T, service *Service) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		service.mu.Lock()
		running := service.running
		service.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("sampler still running after Stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
