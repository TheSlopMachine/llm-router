package dockerhost

import (
	"fmt"
	"math"
	"sort"
)

// MemoryUnitBytes is the allocation unit of memory: one mebibyte.
const MemoryUnitBytes int64 = 1 << 20

// CPUUnitMillicores is the allocation unit of CPU: one millicore.
const CPUUnitMillicores int64 = 1

// millicoresPerCPU converts cores to millicores.
const millicoresPerCPU = 1000

// AllocationShare is one container's claim on a budget resource.
// Share 0 means the container is fixed and receives exactly Minimum.
type AllocationShare struct {
	Minimum int64
	Share   float64
}

// AllocatedLimit is the memory and CPU written to one container.
type AllocatedLimit struct {
	MemoryBytes   int64   `json:"memory_bytes"`
	MemoryLimitMB int     `json:"memory_limit_mb"`
	CPU           float64 `json:"cpu"`
	CPUMillicores int64   `json:"cpu_millicores"`
}

// CPUMillicores converts cores to millicores.
func CPUMillicores(cpu float64) int64 {
	return int64(math.Round(cpu * millicoresPerCPU))
}

// CPUCores converts millicores to cores.
func CPUCores(millicores int64) float64 {
	return float64(millicores) / millicoresPerCPU
}

func nanoCPUs(cpu float64) int64 {
	return CPUMillicores(cpu) * 1_000_000
}

// AggregateMinimum is the smallest budget that can satisfy every minimum
// and every share of one resource.
func AggregateMinimum(shares map[string]AllocationShare) (int64, error) {
	if len(shares) == 0 {
		return 0, fmt.Errorf("allocation is empty")
	}
	var fixed, shareMins, shareFloor int64
	hasShare := false
	for key, item := range shares {
		if item.Minimum <= 0 {
			return 0, fmt.Errorf("allocation %q: minimum must be positive", key)
		}
		if item.Share == 0 {
			fixed += item.Minimum
			continue
		}
		if math.IsNaN(item.Share) || math.IsInf(item.Share, 0) || item.Share <= 0 || item.Share > 1 {
			return 0, fmt.Errorf("allocation %q: share must be in (0, 1]", key)
		}
		hasShare = true
		shareMins += item.Minimum
		needed := int64(math.Ceil(float64(item.Minimum) / item.Share))
		if needed > shareFloor {
			shareFloor = needed
		}
	}
	if !hasShare {
		return fixed, nil
	}
	minimum := fixed + shareMins
	if floor := fixed + shareFloor; floor > minimum {
		minimum = floor
	}
	return minimum, nil
}

// Allocate splits budget across shares. Memory and CPU use the same
// steps. unit is the rounding unit: MemoryUnitBytes or 1 millicore.
func Allocate(budget int64, shares map[string]AllocationShare, unit int64) (map[string]int64, error) {
	if unit <= 0 {
		return nil, fmt.Errorf("allocation unit must be positive")
	}
	minimum, err := AggregateMinimum(shares)
	if err != nil {
		return nil, err
	}
	if budget < minimum {
		return nil, fmt.Errorf("budget %d is below the aggregate minimum %d", budget, minimum)
	}
	allocated := make(map[string]int64, len(shares))
	var fixed int64
	shareKeys := make([]string, 0, len(shares))
	var shareSum float64
	for key, item := range shares {
		if item.Share == 0 {
			allocated[key] = item.Minimum
			fixed += item.Minimum
			continue
		}
		shareKeys = append(shareKeys, key)
		shareSum += item.Share
	}
	if shareSum > 1+1e-9 {
		return nil, fmt.Errorf("shares sum to more than 100%%")
	}
	pool := budget - fixed
	if pool < 0 {
		return nil, fmt.Errorf("budget %d is below the fixed minima %d", budget, fixed)
	}
	if len(shareKeys) == 0 {
		return allocated, checkAllocations(budget, shares, allocated)
	}
	sort.Strings(shareKeys)
	type remainder struct {
		key      string
		fraction float64
	}
	remainders := make([]remainder, 0, len(shareKeys))
	var floored int64
	poolUnits := float64(pool) / float64(unit)
	for _, key := range shareKeys {
		raw := shares[key].Share * poolUnits
		units := int64(math.Floor(raw + 1e-12))
		allocated[key] = units * unit
		floored += units
		remainders = append(remainders, remainder{key: key, fraction: raw - float64(units)})
	}
	targetUnits := int64(math.Floor(shareSum*poolUnits + 1e-12))
	leftover := targetUnits - floored
	sort.SliceStable(remainders, func(left, right int) bool {
		if remainders[left].fraction != remainders[right].fraction {
			return remainders[left].fraction > remainders[right].fraction
		}
		return remainders[left].key < remainders[right].key
	})
	for index := int64(0); index < leftover && int(index) < len(remainders); index++ {
		allocated[remainders[index].key] += unit
	}
	return allocated, checkAllocations(budget, shares, allocated)
}

func checkAllocations(budget int64, shares map[string]AllocationShare, allocated map[string]int64) error {
	var total int64
	for key, item := range shares {
		value := allocated[key]
		if value < item.Minimum {
			return fmt.Errorf("allocation %q: %d is below the minimum %d", key, value, item.Minimum)
		}
		total += value
	}
	if total > budget {
		return fmt.Errorf("allocated %d exceeds budget %d", total, budget)
	}
	return nil
}

func allocationShares(allocation map[string]ContainerAllocation) (map[string]AllocationShare, map[string]AllocationShare, error) {
	memoryShares := make(map[string]AllocationShare, len(allocation))
	cpuShares := make(map[string]AllocationShare, len(allocation))
	for key, item := range allocation {
		if math.IsNaN(item.CPUMinimum) || math.IsInf(item.CPUMinimum, 0) {
			return nil, nil, fmt.Errorf("cpu: allocation %q: minimum must be finite", key)
		}
		memoryShares[key] = AllocationShare{Minimum: item.MemoryMinimumBytes, Share: item.MemoryShare}
		cpuShares[key] = AllocationShare{Minimum: CPUMillicores(item.CPUMinimum), Share: item.CPUShare}
	}
	return memoryShares, cpuShares, nil
}

// AllocateContainers splits a CPU and memory budget across the flattened
// allocation table.
func AllocateContainers(cpuBudget float64, memoryBudget int64, allocation map[string]ContainerAllocation) (map[string]AllocatedLimit, error) {
	if math.IsNaN(cpuBudget) || math.IsInf(cpuBudget, 0) || cpuBudget <= 0 {
		return nil, fmt.Errorf("cpu: budget must be positive and finite")
	}
	memoryShares, cpuShares, err := allocationShares(allocation)
	if err != nil {
		return nil, err
	}
	memory, err := Allocate(memoryBudget, memoryShares, MemoryUnitBytes)
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	cpu, err := Allocate(CPUMillicores(cpuBudget), cpuShares, CPUUnitMillicores)
	if err != nil {
		return nil, fmt.Errorf("cpu: %w", err)
	}
	result := make(map[string]AllocatedLimit, len(allocation))
	for key := range allocation {
		result[key] = AllocatedLimit{
			MemoryBytes:   memory[key],
			MemoryLimitMB: int(memory[key] / MemoryUnitBytes),
			CPU:           CPUCores(cpu[key]),
			CPUMillicores: cpu[key],
		}
	}
	return result, nil
}

// AggregateMinima returns the CPU and memory floors of an allocation table.
func AggregateMinima(allocation map[string]ContainerAllocation) (cpu float64, memoryBytes int64, err error) {
	memoryShares, cpuShares, err := allocationShares(allocation)
	if err != nil {
		return 0, 0, err
	}
	memoryBytes, err = AggregateMinimum(memoryShares)
	if err != nil {
		return 0, 0, fmt.Errorf("memory: %w", err)
	}
	cpuMillicores, err := AggregateMinimum(cpuShares)
	if err != nil {
		return 0, 0, fmt.Errorf("cpu: %w", err)
	}
	return CPUCores(cpuMillicores), memoryBytes, nil
}

// ContainerAllocation is one flattened allocation row.
type ContainerAllocation struct {
	MemoryMinimumBytes int64
	MemoryShare        float64
	CPUMinimum         float64
	CPUShare           float64
}
