// Package performance samples the resource use of the router and of its
// Docker containers for the dashboard. It samples while the dashboard reads
// and stops after idleTimeout without reads. A sample from before a stop is
// served only marked Stale, and only until the new run has its first sample.
package performance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

// Sampler bounds. Disk use makes the daemon walk its layers, so storage
// samples less often than CPU and memory.
const (
	sampleInterval  = 5 * time.Second
	storageInterval = time.Minute
	idleTimeout     = time.Minute
	sampleTimeout   = 30 * time.Second
)

// Host roles.
const (
	HostRouter = "router"
	HostDocker = "docker"
)

// Breakdown splits one resource of a host. CPU values are percent of the
// whole host, memory and storage values are bytes. Router, Docker and
// Other are parts of the used share: Total minus their sum is free.
type Breakdown struct {
	Total  float64 `json:"total"`
	Router float64 `json:"router"`
	Docker float64 `json:"docker"`
	Other  float64 `json:"other"`
}

// breakdown fills Other with the used share the router and Docker do not
// explain. Measurement skew never makes it negative.
func breakdown(total, used, router, docker float64) Breakdown {
	return Breakdown{Total: total, Router: router, Docker: docker, Other: max(used-router-docker, 0)}
}

// Host is the resource use of one machine. The router host carries the
// router and, when Docker runs on the same machine, its containers. A
// Docker host on another machine carries the containers only.
type Host struct {
	Role string `json:"role"`
	// HasDocker is true when Docker runs on this machine: its part of the
	// breakdown is real, not zero for lack of containers.
	HasDocker bool      `json:"has_docker"`
	CPU       Breakdown `json:"cpu"`
	Memory    Breakdown `json:"memory"`
	Storage   Breakdown `json:"storage"`
}

// Container is the resource use of one container of this router. CPU is
// percent of its Docker host.
type Container struct {
	PluginID     string  `json:"plugin_id"`
	PluginName   string  `json:"plugin_name"`
	Role         string  `json:"role"`
	Key          string  `json:"key"`
	Service      string  `json:"service"`
	State        string  `json:"state"`
	Health       string  `json:"health"`
	ExitCode     int     `json:"exit_code"`
	CPUPercent   float64 `json:"cpu_percent"`
	MemoryBytes  float64 `json:"memory_bytes"`
	StorageBytes float64 `json:"storage_bytes"`
}

// Snapshot is one sample. DockerError is why Docker could not be read;
// the router host stays valid. DockerHostError is why the counters of a
// Docker host on another machine could not be read. Stale marks the last
// sample of an earlier run, served while the new run takes its first sample.
type Snapshot struct {
	Stale            bool        `json:"stale"`
	SampledAt        time.Time   `json:"sampled_at"`
	Hosts            []Host      `json:"hosts"`
	Containers       []Container `json:"containers"`
	DockerConfigured bool        `json:"docker_configured"`
	DockerError      string      `json:"docker_error"`
	DockerHostError  string      `json:"docker_host_error"`
}

// Options wires the service.
type Options struct {
	Docker *dockerhost.Service
	// DatabasePaths are the router's SQLite files. Their sizes, with the
	// WAL and shared-memory files, are the router's storage. The volume of
	// the first one is the router host's storage.
	DatabasePaths []string
	// PluginNames maps plugin IDs to display names.
	PluginNames func(ctx context.Context) (map[string]string, error)
	Logger      *slog.Logger
}

// Service samples on demand. The zero value is not usable: call New.
type Service struct {
	options Options
	process *process.Process

	mu       sync.Mutex
	running  bool
	lastRead time.Time
	ready    chan struct{}
	snapshot Snapshot
	failure  error
	stop     context.CancelFunc

	// Sampler state, owned by the sampler goroutine.
	// deferStorage skips the slow disk read in the first sample of a run: the
	// last reading of the previous run stands until the next tick.
	deferStorage  bool
	storageAt     time.Time
	routerStorage Breakdown
	dockerStorage *dockerhost.StorageUsage
	previousHost  *dockergateway.HostStats
}

// New builds the service. It reads the router process handle once.
func New(options Options) (*Service, error) {
	if len(options.DatabasePaths) == 0 {
		return nil, fmt.Errorf("performance: database paths are required")
	}
	handle, err := process.NewProcess(int32(os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("performance: open router process: %w", err)
	}
	return &Service{options: options, process: handle}, nil
}

// Snapshot returns the latest sample of the running sampler. A read that
// starts the sampler returns the last sample of the previous run at once,
// marked Stale, while the new run takes its first sample. Only the first read
// ever waits. A new run that fails returns its failure, never a stale sample.
func (service *Service) Snapshot(ctx context.Context) (Snapshot, error) {
	service.mu.Lock()
	service.lastRead = time.Now()
	if !service.running {
		service.start()
	}
	ready := service.ready
	if !closed(ready) && !service.snapshot.SampledAt.IsZero() {
		stale := service.snapshot
		stale.Stale = true
		service.mu.Unlock()
		return stale, nil
	}
	service.mu.Unlock()
	// A sampled run answers even when ctx is done: select picks among ready
	// cases at random.
	select {
	case <-ready:
	default:
		select {
		case <-ready:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.failure != nil {
		return Snapshot{}, service.failure
	}
	return service.snapshot, nil
}

func closed(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

// Stop ends a running sampler.
func (service *Service) Stop() {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.stop != nil {
		service.stop()
	}
}

// start launches the sampler. The caller holds mu.
func (service *Service) start() {
	ctx, cancel := context.WithCancel(context.Background())
	service.running = true
	service.ready = make(chan struct{})
	service.stop = cancel
	service.failure = nil
	// A sample that reports a Docker fault is a state that may have passed:
	// it is never served again, the read waits for a new one instead.
	if service.snapshot.DockerError != "" || service.snapshot.DockerHostError != "" {
		service.snapshot = Snapshot{}
	}
	service.deferStorage = service.dockerStorage != nil
	service.storageAt = time.Time{}
	service.previousHost = nil
	ready := service.ready
	go func() {
		defer cancel()
		ticker := time.NewTicker(sampleInterval)
		defer ticker.Stop()
		first := true
		for {
			service.sampleOnce(ctx)
			if first {
				close(ready)
				first = false
			}
			select {
			case <-ctx.Done():
				service.halt()
				return
			case <-ticker.C:
			}
			if service.idle() {
				return
			}
		}
	}()
}

// idle stops the sampler after idleTimeout without reads.
func (service *Service) idle() bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	if time.Since(service.lastRead) < idleTimeout {
		return false
	}
	service.running = false
	service.stop = nil
	return true
}

// halt marks the sampler stopped after Stop.
func (service *Service) halt() {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.running = false
	service.stop = nil
}

// sampleOnce stores one sample. A sample cut short by Stop is no reading:
// its Docker calls fail with the cancellation, not with a Docker fault.
func (service *Service) sampleOnce(ctx context.Context) {
	sampleContext, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	snapshot, err := service.sample(sampleContext)
	if ctx.Err() != nil {
		service.mu.Lock()
		defer service.mu.Unlock()
		service.failure = fmt.Errorf("performance sampler stopped: %w", ctx.Err())
		return
	}
	if err != nil && service.options.Logger != nil {
		service.options.Logger.Warn("Performance sample fails", "error", err)
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	service.failure = err
	if err == nil {
		service.snapshot = snapshot
	}
}

// sample reads the router host, then Docker. A router host failure fails
// the sample. A Docker failure is part of the snapshot.
func (service *Service) sample(ctx context.Context) (Snapshot, error) {
	withStorage := !service.deferStorage && time.Since(service.storageAt) >= storageInterval
	service.deferStorage = false
	router, err := service.readRouterHost(ctx, withStorage)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{SampledAt: time.Now().UTC(), Hosts: []Host{}, Containers: []Container{}}
	usage, dockerErr := service.readDocker(ctx, withStorage)
	if withStorage {
		service.storageAt = time.Now()
	}
	if fault, ok := dockerhost.AsFault(dockerErr); ok && fault.Reason == dockerhost.ReasonUnconfigured {
		snapshot.Hosts = append(snapshot.Hosts, router.host(nil))
		return snapshot, nil
	}
	snapshot.DockerConfigured = true
	if dockerErr != nil {
		snapshot.DockerError = dockerErr.Error()
		snapshot.Hosts = append(snapshot.Hosts, router.host(nil))
		return snapshot, nil
	}
	names, err := service.pluginNames(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.Containers = containers(usage, service.dockerStorage, names)
	if usage.OnThisMachine {
		snapshot.Hosts = append(snapshot.Hosts, router.host(localShare(usage, service.dockerStorage)))
		return snapshot, nil
	}
	snapshot.Hosts = append(snapshot.Hosts, router.host(nil))
	if usage.HostError != nil {
		snapshot.DockerHostError = usage.HostError.Error()
	} else if usage.Host != nil {
		snapshot.Hosts = append(snapshot.Hosts, dockerHost(usage, *usage.Host, service.previousHost, service.dockerStorage))
		service.previousHost = usage.Host
	}
	return snapshot, nil
}

func (service *Service) readDocker(ctx context.Context, withStorage bool) (dockerhost.Usage, error) {
	if service.options.Docker == nil {
		return dockerhost.Usage{}, &dockerhost.Fault{Reason: dockerhost.ReasonUnconfigured, Message: "docker is not available in this router"}
	}
	usage, err := service.options.Docker.Usage(ctx, withStorage)
	if err != nil {
		return dockerhost.Usage{}, err
	}
	if usage.Storage != nil {
		service.dockerStorage = usage.Storage
	}
	return usage, nil
}

func (service *Service) pluginNames(ctx context.Context) (map[string]string, error) {
	if service.options.PluginNames == nil {
		return map[string]string{}, nil
	}
	names, err := service.options.PluginNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("read plugin names: %w", err)
	}
	return names, nil
}

// routerSample is one reading of the router host.
type routerSample struct {
	cpuBusy, routerCPU                    float64
	memoryTotal, memoryUsed, routerMemory float64
	storage                               Breakdown
}

// share is the Docker part of the router host, in router host units.
type share struct {
	cpu, memory, storage float64
}

func (sample routerSample) host(docker *share) Host {
	hasDocker := docker != nil
	if docker == nil {
		docker = &share{}
	}
	storage := sample.storage
	storage = breakdown(storage.Total, storage.Router+storage.Other, storage.Router, docker.storage)
	return Host{
		Role:      HostRouter,
		HasDocker: hasDocker,
		CPU:       breakdown(100, sample.cpuBusy, sample.routerCPU, docker.cpu),
		Memory:    breakdown(sample.memoryTotal, sample.memoryUsed, sample.routerMemory, docker.memory),
		Storage:   storage,
	}
}

// readRouterHost reads the router host and the router process. Storage is
// read again only when asked, otherwise the last reading stays.
func (service *Service) readRouterHost(ctx context.Context, withStorage bool) (routerSample, error) {
	busy, err := cpu.PercentWithContext(ctx, 0, false)
	if err != nil {
		return routerSample{}, fmt.Errorf("read host CPU: %w", err)
	}
	if len(busy) != 1 {
		return routerSample{}, fmt.Errorf("read host CPU: %d values, want 1", len(busy))
	}
	routerCPU, err := service.process.PercentWithContext(ctx, 0)
	if err != nil {
		return routerSample{}, fmt.Errorf("read router CPU: %w", err)
	}
	memory, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return routerSample{}, fmt.Errorf("read host memory: %w", err)
	}
	routerMemory, err := service.process.MemoryInfoWithContext(ctx)
	if err != nil {
		return routerSample{}, fmt.Errorf("read router memory: %w", err)
	}
	if withStorage {
		storage, err := service.readRouterStorage(ctx)
		if err != nil {
			return routerSample{}, err
		}
		service.routerStorage = storage
	}
	return routerSample{
		cpuBusy:      busy[0],
		routerCPU:    routerCPU / float64(runtime.NumCPU()),
		memoryTotal:  float64(memory.Total),
		memoryUsed:   float64(memory.Total - memory.Available),
		routerMemory: float64(routerMemory.RSS),
		storage:      service.routerStorage,
	}, nil
}

// readRouterStorage reads the volume of the database and the size of the
// router's SQLite files. Other holds the rest of the used space until the
// Docker share is known.
func (service *Service) readRouterStorage(ctx context.Context) (Breakdown, error) {
	volume, err := disk.UsageWithContext(ctx, filepath.Dir(service.options.DatabasePaths[0]))
	if err != nil {
		return Breakdown{}, fmt.Errorf("read database volume: %w", err)
	}
	var files float64
	for _, path := range service.options.DatabasePaths {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return Breakdown{}, fmt.Errorf("read database file size: %w", err)
			}
			files += float64(info.Size())
		}
	}
	return breakdown(float64(volume.Total), float64(volume.Used), files, 0), nil
}

// localShare converts container use on this machine into router host
// units. The Docker VM (WSL, Docker Desktop) may see fewer CPUs than the
// host: container CPU is a share of the Docker host.
func localShare(usage dockerhost.Usage, storage *dockerhost.StorageUsage) *share {
	result := &share{}
	hostCPUs := float64(runtime.NumCPU())
	dockerCPUs := float64(usage.CPUCount)
	if dockerCPUs <= 0 {
		dockerCPUs = hostCPUs
	}
	for _, container := range usage.Containers {
		result.cpu += container.CPUPercent * dockerCPUs / hostCPUs
		result.memory += float64(container.MemoryBytes)
	}
	if storage != nil {
		result.storage = float64(storage.TotalBytes)
	}
	return result
}

// dockerHost builds the row of a Docker host on another machine. CPU busy
// time is the change since the previous reading, or the average since boot
// on the first one.
func dockerHost(usage dockerhost.Usage, current dockergateway.HostStats, previous *dockergateway.HostStats, storage *dockerhost.StorageUsage) Host {
	busy, total := float64(current.CPUBusy), float64(current.CPUTotal)
	if previous != nil && current.CPUTotal > previous.CPUTotal {
		busy, total = float64(current.CPUBusy-previous.CPUBusy), float64(current.CPUTotal-previous.CPUTotal)
	}
	busyPercent := 0.0
	if total > 0 {
		busyPercent = busy / total * 100
	}
	var cpuUse, memoryUse, storageUse float64
	for _, container := range usage.Containers {
		cpuUse += container.CPUPercent
		memoryUse += float64(container.MemoryBytes)
	}
	if storage != nil {
		storageUse = float64(storage.TotalBytes)
	}
	return Host{
		Role:      HostDocker,
		HasDocker: true,
		CPU:       breakdown(100, busyPercent, 0, cpuUse),
		Memory:    breakdown(float64(current.MemoryTotal), float64(current.MemoryTotal-current.MemoryAvailable), 0, memoryUse),
		Storage:   breakdown(float64(current.StorageTotal), float64(current.StorageTotal-current.StorageFree), 0, storageUse),
	}
}

// containers builds the table rows. A container's storage is its writable
// layer plus the volumes it mounts.
func containers(usage dockerhost.Usage, storage *dockerhost.StorageUsage, names map[string]string) []Container {
	rows := make([]Container, 0, len(usage.Containers))
	for _, container := range usage.Containers {
		row := Container{
			PluginID:    container.PluginID,
			PluginName:  names[container.PluginID],
			Role:        container.Role,
			Key:         container.Key,
			Service:     container.Service,
			State:       container.State,
			Health:      container.Health,
			ExitCode:    container.ExitCode,
			CPUPercent:  container.CPUPercent,
			MemoryBytes: float64(container.MemoryBytes),
		}
		if row.PluginName == "" {
			row.PluginName = container.PluginID
		}
		if storage != nil {
			row.StorageBytes = float64(storage.LayerBytes[container.ID])
			for _, volume := range container.Volumes {
				row.StorageBytes += float64(storage.VolumeBytes[volume])
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(left, right int) bool {
		if rows[left].PluginName != rows[right].PluginName {
			return rows[left].PluginName < rows[right].PluginName
		}
		if rows[left].Key != rows[right].Key {
			return rows[left].Key < rows[right].Key
		}
		return rows[left].Service < rows[right].Service
	})
	return rows
}
