package dockerhost

import (
	"testing"
)

func TestAllocateFixedPlusShares(t *testing.T) {
	shares := map[string]AllocationShare{
		"egress":      {Minimum: 128 << 20},
		"llama-cpp-1": {Minimum: 1 << 30, Share: 0.5},
		"llama-cpp-2": {Minimum: 1 << 30, Share: 0.5},
	}
	allocated, err := Allocate(16<<30, shares, MemoryUnitBytes)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if allocated["egress"] != 128<<20 {
		t.Errorf("egress = %d, want 128 MiB", allocated["egress"])
	}
	if allocated["llama-cpp-1"] != 8128<<20 || allocated["llama-cpp-2"] != 8128<<20 {
		t.Errorf("llama = %d and %d, want 8128 MiB each", allocated["llama-cpp-1"], allocated["llama-cpp-2"])
	}
	if allocated["egress"]+allocated["llama-cpp-1"]+allocated["llama-cpp-2"] != 16<<30 {
		t.Errorf("total = %d, want 16 GiB", allocated["egress"]+allocated["llama-cpp-1"]+allocated["llama-cpp-2"])
	}
}

func TestAllocateLargestRemainder(t *testing.T) {
	shares := map[string]AllocationShare{
		"alpha": {Minimum: 1, Share: 0.5},
		"beta":  {Minimum: 1, Share: 0.5},
	}
	allocated, err := Allocate(1001, shares, 1)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if allocated["alpha"]+allocated["beta"] != 1001 {
		t.Fatalf("total = %d, want 1001", allocated["alpha"]+allocated["beta"])
	}
	if allocated["alpha"] != 501 || allocated["beta"] != 500 {
		t.Errorf("got alpha=%d beta=%d, want 501 and 500", allocated["alpha"], allocated["beta"])
	}
}

func TestAllocateShareBelowMinimum(t *testing.T) {
	shares := map[string]AllocationShare{
		"worker": {Minimum: 800, Share: 0.5},
		"other":  {Minimum: 100, Share: 0.5},
	}
	if _, err := Allocate(1000, shares, 1); err == nil {
		t.Fatal("expected share below minimum to fail")
	}
}

func TestAllocateBudgetBelowAggregateMinimum(t *testing.T) {
	shares := map[string]AllocationShare{
		"egress": {Minimum: 128},
		"app":    {Minimum: 1024, Share: 1},
	}
	if _, err := Allocate(1000, shares, 1); err == nil {
		t.Fatal("expected budget below aggregate minimum to fail")
	}
}

func TestAllocatePartialShareSum(t *testing.T) {
	shares := map[string]AllocationShare{
		"alpha": {Minimum: 100, Share: 0.3},
		"beta":  {Minimum: 100, Share: 0.3},
	}
	allocated, err := Allocate(1000, shares, 1)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if allocated["alpha"] != 300 || allocated["beta"] != 300 {
		t.Errorf("got alpha=%d beta=%d, want 300 each", allocated["alpha"], allocated["beta"])
	}
}

func TestAggregateMinimumShareOnlyAndFixedOnly(t *testing.T) {
	fixedOnly := map[string]AllocationShare{
		"egress":  {Minimum: 128},
		"sidecar": {Minimum: 64},
	}
	got, err := AggregateMinimum(fixedOnly)
	if err != nil || got != 192 {
		t.Fatalf("fixed-only minimum = %d, %v, want 192", got, err)
	}
	shareOnly := map[string]AllocationShare{
		"llama-cpp-1": {Minimum: 1024, Share: 0.5},
		"llama-cpp-2": {Minimum: 1024, Share: 0.5},
	}
	got, err = AggregateMinimum(shareOnly)
	if err != nil || got != 2048 {
		t.Fatalf("share-only minimum = %d, %v, want 2048", got, err)
	}
	mixed := map[string]AllocationShare{
		"egress":      {Minimum: 128},
		"llama-cpp-1": {Minimum: 1024, Share: 0.5},
		"llama-cpp-2": {Minimum: 1024, Share: 0.5},
	}
	got, err = AggregateMinimum(mixed)
	if err != nil || got != 2176 {
		t.Fatalf("mixed minimum = %d, %v, want 2176", got, err)
	}
}

func TestAllocateContainersSample(t *testing.T) {
	allocation := map[string]ContainerAllocation{
		"llama-cpp-1": {MemoryMinimumBytes: 1 << 30, MemoryShare: 0.5, CPUMinimum: 1, CPUShare: 0.5},
		"llama-cpp-2": {MemoryMinimumBytes: 1 << 30, MemoryShare: 0.5, CPUMinimum: 1, CPUShare: 0.5},
		"egress":      {MemoryMinimumBytes: 128 << 20, CPUMinimum: 0.1},
	}
	cpuMin, memoryMin, err := AggregateMinima(allocation)
	if err != nil {
		t.Fatalf("AggregateMinima: %v", err)
	}
	if memoryMin != (128<<20)+(2<<30) {
		t.Errorf("memory minimum = %d, want %d", memoryMin, (128<<20)+(2<<30))
	}
	if cpuMin != 2.1 {
		t.Errorf("cpu minimum = %g, want 2.1", cpuMin)
	}
	allocated, err := AllocateContainers(8, 16<<30, allocation)
	if err != nil {
		t.Fatalf("AllocateContainers: %v", err)
	}
	if allocated["egress"].MemoryLimitMB != 128 || allocated["egress"].CPU != 0.1 {
		t.Errorf("egress = %+v", allocated["egress"])
	}
	if allocated["llama-cpp-1"].MemoryLimitMB != 8128 || allocated["llama-cpp-2"].MemoryLimitMB != 8128 {
		t.Errorf("llama memory = %d and %d", allocated["llama-cpp-1"].MemoryLimitMB, allocated["llama-cpp-2"].MemoryLimitMB)
	}
	if allocated["llama-cpp-1"].CPUMillicores != 3950 || allocated["llama-cpp-2"].CPUMillicores != 3950 {
		t.Errorf("llama cpu millicores = %d and %d, want 3950", allocated["llama-cpp-1"].CPUMillicores, allocated["llama-cpp-2"].CPUMillicores)
	}
}

func TestAllocationRejectsNonFiniteInputs(t *testing.T) {
	nan := 0.0
	nan = nan / nan
	if _, err := AggregateMinimum(map[string]AllocationShare{"app": {Minimum: 100, Share: nan}}); err == nil {
		t.Fatal("expected NaN share to fail")
	}
	if _, _, err := AggregateMinima(map[string]ContainerAllocation{"app": {MemoryMinimumBytes: 1 << 20, CPUMinimum: nan}}); err == nil {
		t.Fatal("expected NaN cpu minimum to fail")
	}
	if _, err := AllocateContainers(nan, 1<<30, map[string]ContainerAllocation{"app": {MemoryMinimumBytes: 1 << 20, CPUMinimum: 1}}); err == nil {
		t.Fatal("expected NaN cpu budget to fail")
	}
	if _, err := AllocateContainers(-1, 1<<30, map[string]ContainerAllocation{"app": {MemoryMinimumBytes: 1 << 20, CPUMinimum: 1}}); err == nil {
		t.Fatal("expected negative cpu budget to fail")
	}
}
