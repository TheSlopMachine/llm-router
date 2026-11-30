package performance

import (
	"runtime"
	"testing"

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
		Role:    HostRouter,
		CPU:     Breakdown{Total: 100, Router: 2, Docker: 5, Other: 33},
		Memory:  Breakdown{Total: 4000, Router: 100, Docker: 500, Other: 1400},
		Storage: Breakdown{Total: 10000, Router: 50, Docker: 1000, Other: 4950},
	}
	if host != want {
		t.Fatalf("host %+v, want %+v", host, want)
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
		Role:    HostDocker,
		CPU:     Breakdown{Total: 100, Docker: 10, Other: 15},
		Memory:  Breakdown{Total: 8 << 20, Docker: 1 << 20, Other: 3 << 20},
		Storage: Breakdown{Total: 1000, Docker: 100, Other: 500},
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
