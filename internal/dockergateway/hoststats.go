package dockergateway

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// HostStats are the counters of the Docker host as a container sees them.
// /proc/stat and /proc/meminfo are not namespaced, and the root filesystem
// of a container lives in the daemon's storage. CPU values are cumulative
// clock ticks: the reader computes busy time between two samples. Memory
// and storage values are bytes.
type HostStats struct {
	CPUBusy         uint64 `json:"cpu_busy"`
	CPUTotal        uint64 `json:"cpu_total"`
	MemoryTotal     uint64 `json:"memory_total"`
	MemoryAvailable uint64 `json:"memory_available"`
	StorageTotal    uint64 `json:"storage_total"`
	StorageFree     uint64 `json:"storage_free"`
}

// CommandHostStats is the gateway command that prints HostStats as JSON.
const CommandHostStats = "host-stats"

// ReadProcStat fills the CPU counters from /proc/stat: the first "cpu"
// line sums every core. Idle and iowait count as not busy.
func (stats *HostStats) ReadProcStat(reader io.Reader) error {
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		var total, idle uint64
		for index, field := range fields[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return fmt.Errorf("parse /proc/stat cpu field %d: %w", index, err)
			}
			// guest and guest_nice (fields 9 and 10) are already in user and nice.
			if index >= 8 {
				break
			}
			total += value
			if index == 3 || index == 4 {
				idle += value
			}
		}
		stats.CPUTotal = total
		stats.CPUBusy = total - idle
		return nil
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return fmt.Errorf("/proc/stat has no cpu line")
}

// ReadMeminfo fills the memory values from /proc/meminfo.
func (stats *HostStats) ReadMeminfo(reader io.Reader) error {
	found := 0
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		name, rest, ok := strings.Cut(scanner.Text(), ":")
		if !ok || (name != "MemTotal" && name != "MemAvailable") {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return fmt.Errorf("parse /proc/meminfo %s: no value", name)
		}
		kibibytes, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return fmt.Errorf("parse /proc/meminfo %s: %w", name, err)
		}
		if name == "MemTotal" {
			stats.MemoryTotal = kibibytes << 10
		} else {
			stats.MemoryAvailable = kibibytes << 10
		}
		found++
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if found != 2 {
		return fmt.Errorf("/proc/meminfo lacks MemTotal or MemAvailable")
	}
	return nil
}

// EncodeJSON writes stats as one JSON line without pulling encoding/json
// into the embedded gateway binary.
func (stats HostStats) EncodeJSON(writer io.Writer) error {
	_, err := fmt.Fprintf(writer,
		`{"cpu_busy":%d,"cpu_total":%d,"memory_total":%d,"memory_available":%d,"storage_total":%d,"storage_free":%d}`+"\n",
		stats.CPUBusy, stats.CPUTotal, stats.MemoryTotal, stats.MemoryAvailable, stats.StorageTotal, stats.StorageFree,
	)
	return err
}
