package dockerhost

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
)

// Usage call bounds. A stats call waits for two daemon stat cycles, about a
// second, so the workers bound how many such waits overlap.
const (
	usageWorkers       = 16
	usageCallTimeout   = 10 * time.Second
	hostStatsByteLimit = 4096
)

// ContainerUsage is the resource use of one container of this router.
type ContainerUsage struct {
	ID       string `json:"id"`
	PluginID string `json:"plugin_id"`
	// Role is container, service or gateway. Key is empty for a gateway.
	Role     string `json:"role"`
	Key      string `json:"key"`
	Service  string `json:"service"`
	State    string `json:"state"`
	Health   string `json:"health"`
	ExitCode int    `json:"exit_code"`
	// CPUPercent is the share of the whole Docker host, 0..100.
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes uint64  `json:"memory_bytes"`
	// Volumes are the volume names the container mounts.
	Volumes []string `json:"volumes"`
	imageID string
}

// StorageUsage is the disk use of this router's objects, in bytes.
type StorageUsage struct {
	// LayerBytes maps a container ID to its writable layer.
	LayerBytes map[string]int64
	// VolumeBytes maps a volume name to its size.
	VolumeBytes map[string]int64
	// TotalBytes sums the images the containers run or the router built,
	// the writable layers and the volumes.
	TotalBytes int64
}

// Usage is the resource use of this router on its Docker host.
type Usage struct {
	// OnThisMachine reports a daemon on the router's machine.
	OnThisMachine bool
	CPUCount      int
	MemoryTotal   int64
	Containers    []ContainerUsage
	// Storage is set when the caller asked for it.
	Storage *StorageUsage
	// Host holds the counters of a Docker host on another machine, read
	// through a running gateway. It is nil on this machine and while no
	// gateway runs.
	Host *dockergateway.HostStats
	// HostError is why the counters of a Docker host on another machine
	// could not be read. The container numbers stay valid.
	HostError error
}

// Usage reads the containers of this router's namespace with their CPU
// and memory use. withStorage adds the disk use, which makes the daemon
// walk its layers. Missing Docker settings return the unconfigured fault.
func (service *Service) Usage(ctx context.Context, withStorage bool) (Usage, error) {
	current, err := service.session(ctx)
	if err != nil {
		return Usage{}, err
	}
	usage := Usage{
		OnThisMachine: current.endpoint.OnThisMachine(),
		CPUCount:      current.info.CPUCount,
		MemoryTotal:   current.info.MemoryTotal,
	}
	listed, err := current.client.ContainerList(ctx, current.namespaceLabels())
	if err != nil {
		return Usage{}, service.faultFromError(err, "list containers")
	}
	usage.Containers, err = service.containerUsages(ctx, current, listed)
	if err != nil {
		return Usage{}, err
	}
	if withStorage {
		storage, err := service.storageUsage(ctx, current, usage.Containers)
		if err != nil {
			return Usage{}, err
		}
		usage.Storage = &storage
	}
	if !usage.OnThisMachine {
		usage.Host, usage.HostError = service.hostStats(ctx, current, listed)
	}
	return usage, nil
}

// containerUsages inspects every listed container and samples the running
// ones in parallel.
func (service *Service) containerUsages(ctx context.Context, current *session, listed []dockerengine.ContainerSummary) ([]ContainerUsage, error) {
	usages := make([]ContainerUsage, len(listed))
	failures := make([]error, len(listed))
	work := make(chan int)
	var group sync.WaitGroup
	for worker := 0; worker < min(usageWorkers, len(listed)); worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for index := range work {
				usages[index], failures[index] = service.containerUsage(ctx, current, listed[index])
			}
		}()
	}
	for index := range listed {
		work <- index
	}
	close(work)
	group.Wait()
	result := make([]ContainerUsage, 0, len(listed))
	for index, failure := range failures {
		if errors.Is(failure, dockerengine.ErrNotFound) {
			continue
		}
		if failure != nil {
			return nil, service.faultFromError(failure, "read container %s", firstName(listed[index]))
		}
		result = append(result, usages[index])
	}
	return result, nil
}

func (service *Service) containerUsage(ctx context.Context, current *session, summary dockerengine.ContainerSummary) (ContainerUsage, error) {
	callContext, cancel := context.WithTimeout(ctx, usageCallTimeout)
	defer cancel()
	details, err := current.client.ContainerInspect(callContext, summary.ID)
	if err != nil {
		return ContainerUsage{}, err
	}
	labels := details.Config.Labels
	status := statusOf(target{}, &details)
	usage := ContainerUsage{
		ID:       details.ID,
		PluginID: labels[labelPlugin],
		Role:     labels[labelRole],
		Key:      labels[labelKey],
		Service:  labels[labelService],
		State:    status.State,
		Health:   status.Health,
		ExitCode: status.ExitCode,
		Volumes:  []string{},
		imageID:  details.Image,
	}
	for _, mount := range details.Mounts {
		if mount.Type == "volume" {
			usage.Volumes = append(usage.Volumes, mount.Name)
		}
	}
	if !details.State.Running {
		return usage, nil
	}
	stats, err := current.client.ContainerStats(callContext, details.ID)
	if err != nil {
		return ContainerUsage{}, err
	}
	usage.CPUPercent = stats.HostCPUPercent()
	usage.MemoryBytes = stats.MemoryStats.WorkingSetBytes()
	return usage, nil
}

// storageUsage reads the disk use of the namespace: the writable layers of
// its containers, its volumes, and the images its containers run or it
// built. Sizes the daemon did not compute count as 0.
func (service *Service) storageUsage(ctx context.Context, current *session, containers []ContainerUsage) (StorageUsage, error) {
	data, err := current.client.SystemDataUsage(ctx)
	if err != nil {
		return StorageUsage{}, service.faultFromError(err, "read disk use")
	}
	storage := StorageUsage{LayerBytes: map[string]int64{}, VolumeBytes: map[string]int64{}}
	owned := map[string]bool{}
	images := map[string]bool{}
	for _, container := range containers {
		owned[container.ID] = true
		images[container.imageID] = true
	}
	for _, image := range data.Images {
		if images[image.ID] || image.Labels[labelNamespace] == current.namespace {
			storage.TotalBytes += max(image.Size, 0)
		}
	}
	for _, container := range data.Containers {
		if owned[container.ID] {
			storage.LayerBytes[container.ID] = max(container.SizeRw, 0)
			storage.TotalBytes += max(container.SizeRw, 0)
		}
	}
	for _, volume := range data.Volumes {
		if volume.Labels[labelNamespace] == current.namespace {
			storage.VolumeBytes[volume.Name] = max(volume.UsageData.Size, 0)
			storage.TotalBytes += max(volume.UsageData.Size, 0)
		}
	}
	return storage, nil
}

// hostStats reads the Docker host counters through the first running
// gateway. Without a running gateway there is nothing to read: nil.
func (service *Service) hostStats(ctx context.Context, current *session, listed []dockerengine.ContainerSummary) (*dockergateway.HostStats, error) {
	for _, summary := range listed {
		if summary.Labels[labelRole] != roleGateway || summary.State != "running" {
			continue
		}
		callContext, cancel := context.WithTimeout(ctx, usageCallTimeout)
		defer cancel()
		result, err := current.client.ExecRun(callContext, summary.ID, dockerengine.ExecConfig{
			Cmd: []string{gatewayBinaryPath, dockergateway.CommandHostStats},
		}, nil, hostStatsByteLimit)
		if err != nil {
			return nil, service.faultFromError(err, "read Docker host counters")
		}
		if result.ExitCode != 0 {
			return nil, newFault(ReasonDaemonError, nil, "read Docker host counters: gateway exited %d: %s", result.ExitCode, result.Stderr)
		}
		var stats dockergateway.HostStats
		if err := json.Unmarshal(result.Stdout, &stats); err != nil {
			return nil, newFault(ReasonDaemonError, err, "read Docker host counters: %v", err)
		}
		return &stats, nil
	}
	return nil, nil
}
