package dockerengine

import (
	"context"
	"net/http"
	"net/url"
)

// ContainerStats is the subset of one stats sample the router reads.
type ContainerStats struct {
	CPUStats    CPUStats    `json:"cpu_stats"`
	PreCPUStats CPUStats    `json:"precpu_stats"`
	MemoryStats MemoryStats `json:"memory_stats"`
}

// CPUStats holds cumulative CPU times in nanoseconds.
type CPUStats struct {
	CPUUsage struct {
		TotalUsage uint64 `json:"total_usage"`
	} `json:"cpu_usage"`
	SystemUsage uint64 `json:"system_cpu_usage"`
}

// MemoryStats holds the memory use of a container in bytes.
type MemoryStats struct {
	Usage uint64            `json:"usage"`
	Stats map[string]uint64 `json:"stats"`
}

// HostCPUPercent is the share of the whole Docker host the container used
// between the two samples, 0..100.
func (stats ContainerStats) HostCPUPercent() float64 {
	container := float64(stats.CPUStats.CPUUsage.TotalUsage) - float64(stats.PreCPUStats.CPUUsage.TotalUsage)
	system := float64(stats.CPUStats.SystemUsage) - float64(stats.PreCPUStats.SystemUsage)
	if container <= 0 || system <= 0 {
		return 0
	}
	return container / system * 100
}

// WorkingSetBytes is the memory use without the reclaimable page cache, as
// docker stats reports it: inactive_file on cgroup v2, total_inactive_file
// on cgroup v1.
func (stats MemoryStats) WorkingSetBytes() uint64 {
	inactive, found := stats.Stats["inactive_file"]
	if !found {
		inactive = stats.Stats["total_inactive_file"]
	}
	if inactive > stats.Usage {
		return 0
	}
	return stats.Usage - inactive
}

// ContainerStats reads one stats sample. The daemon fills precpu_stats
// with the previous sample, so the call takes about a second.
func (client *Client) ContainerStats(ctx context.Context, id string) (ContainerStats, error) {
	var stats ContainerStats
	_, err := client.doJSON(ctx, http.MethodGet, "/containers/"+id+"/stats", url.Values{"stream": {"0"}}, nil, &stats)
	return stats, err
}

// DataUsage is the subset of GET /system/df the router reads. Sizes are
// bytes; -1 means the daemon did not compute it.
type DataUsage struct {
	Images []struct {
		ID     string            `json:"Id"`
		Size   int64             `json:"Size"`
		Labels map[string]string `json:"Labels"`
	} `json:"Images"`
	Containers []struct {
		ID     string `json:"Id"`
		SizeRw int64  `json:"SizeRw"`
	} `json:"Containers"`
	Volumes []struct {
		Name      string            `json:"Name"`
		Labels    map[string]string `json:"Labels"`
		UsageData struct {
			Size int64 `json:"Size"`
		} `json:"UsageData"`
	} `json:"Volumes"`
}

// SystemDataUsage reads the disk use of images, containers and volumes.
// The daemon walks the layers, so the call can take seconds.
func (client *Client) SystemDataUsage(ctx context.Context) (DataUsage, error) {
	var usage DataUsage
	_, err := client.doJSON(ctx, http.MethodGet, "/system/df", nil, nil, &usage)
	return usage, err
}
