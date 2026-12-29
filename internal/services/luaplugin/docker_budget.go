package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"gorm.io/gorm/clause"
)

// DockerLimitsView is the dashboard limits object of one plugin budget.
type DockerLimitsView struct {
	Configurable bool              `json:"configurable"`
	Minimum      DockerLimitAmount `json:"minimum"`
	Allocated    DockerLimitAmount `json:"allocated"`
	Maximum      DockerLimitAmount `json:"maximum"`
	Shared       bool              `json:"shared"`
}

// DockerLimitAmount is one CPU and memory pair.
type DockerLimitAmount struct {
	CPU         float64 `json:"cpu"`
	MemoryBytes int64   `json:"memory_bytes"`
}

// DockerBudgetUpdate is the PUT body of a plugin Docker budget.
type DockerBudgetUpdate struct {
	CPU         float64 `json:"cpu"`
	MemoryBytes int64   `json:"memory_bytes"`
}

// effectiveDockerPolicy builds the Docker policy of one plugin, applying
// the stored budget when the plugin opted in.
func (s *Service) effectiveDockerPolicy(ctx context.Context, pluginRecord *PluginRecord) (dockerhost.Policy, bool, error) {
	policy, declared := pluginRecord.Manifest().DockerPolicy(pluginRecord.ID)
	if !declared {
		return dockerhost.Policy{}, false, nil
	}
	if !policy.Configurable {
		return policy, true, nil
	}
	if err := s.applyDockerBudget(ctx, pluginRecord, &policy, true); err != nil {
		return dockerhost.Policy{}, true, err
	}
	return policy, true, nil
}

func (s *Service) applyDockerBudget(ctx context.Context, pluginRecord *PluginRecord, policy *dockerhost.Policy, persistClamp bool) error {
	cpu, memory, stored, err := s.loadDockerBudget(ctx, pluginRecord)
	if err != nil {
		return err
	}
	hostCPU, hostMemory := s.hostCapacity(ctx)
	policy.HostCPU = hostCPU
	policy.HostMemoryBytes = hostMemory
	clampedCPU, clampedMemory, changed := clampDockerBudget(cpu, memory, policy.MinimumCPU, policy.MinimumMemoryBytes, hostCPU, hostMemory)
	if persistClamp && stored && changed && s.database != nil {
		if err := s.storeDockerBudget(ctx, pluginRecord.ID, clampedCPU, clampedMemory); err != nil {
			return err
		}
	}
	if hostCPU > 0 && hostCPU+1e-9 < policy.MinimumCPU {
		return fmt.Errorf("docker host cpu %g is below the plugin minimum %g", hostCPU, policy.MinimumCPU)
	}
	if hostMemory > 0 && hostMemory < policy.MinimumMemoryBytes {
		return fmt.Errorf("docker host memory %d is below the plugin minimum %d", hostMemory, policy.MinimumMemoryBytes)
	}
	allocated, err := dockerhost.AllocateContainers(clampedCPU, clampedMemory, policy.Allocation)
	if err != nil {
		return fmt.Errorf("allocate docker budget: %w", err)
	}
	policy.BudgetCPU = clampedCPU
	policy.BudgetMemoryBytes = clampedMemory
	policy.Allocated = allocated
	policy.Directives.CPULimit = clampedCPU
	policy.Directives.MemoryLimitMB = int(clampedMemory >> 20)
	return nil
}

func clampDockerBudget(cpu float64, memory int64, minimumCPU float64, minimumMemory int64, hostCPU float64, hostMemory int64) (float64, int64, bool) {
	changed := false
	if cpu < minimumCPU {
		cpu = minimumCPU
		changed = true
	}
	if memory < minimumMemory {
		memory = minimumMemory
		changed = true
	}
	if hostCPU > 0 && hostCPU >= minimumCPU && cpu > hostCPU {
		cpu = hostCPU
		changed = true
	}
	if hostMemory > 0 && hostMemory >= minimumMemory && memory > hostMemory {
		memory = hostMemory
		changed = true
	}
	return cpu, memory, changed
}

func (s *Service) loadDockerBudget(ctx context.Context, pluginRecord *PluginRecord) (float64, int64, bool, error) {
	manifest := pluginRecord.Manifest()
	cpu := manifest.Docker.Limits.CPU
	memory := manifest.Docker.Limits.MemoryBytes
	if s.database == nil {
		return cpu, memory, false, nil
	}
	row, err := query.First[record.PluginDockerBudget](ctx, s.database, clause.Eq{Column: "plugin_id", Value: pluginRecord.ID})
	if err != nil {
		if errors.Is(db.Translate(err), apierrors.ErrNotFound) {
			return cpu, memory, false, nil
		}
		return 0, 0, false, fmt.Errorf("read docker budget: %w", db.Translate(err))
	}
	return dockerhost.CPUCores(row.CPUMillicores), row.MemoryBytes, true, nil
}

func (s *Service) storeDockerBudget(ctx context.Context, pluginID string, cpu float64, memory int64) error {
	if s.database == nil {
		return fmt.Errorf("luaplugin sqlite handle is not configured: %w", apierrors.ErrInvalidInput)
	}
	row := record.PluginDockerBudget{
		PluginID:      pluginID,
		CPUMillicores: dockerhost.CPUMillicores(cpu),
		MemoryBytes:   memory,
		UpdatedAt:     time.Now().UTC(),
	}
	if err := query.Create(ctx, s.database, &row, clause.OnConflict{Columns: []clause.Column{{Name: "plugin_id"}}, UpdateAll: true}); err != nil {
		return fmt.Errorf("store docker budget: %w", db.Translate(err))
	}
	return nil
}

func (s *Service) hostCapacity(ctx context.Context) (float64, int64) {
	host := s.dockerHost()
	if host == nil {
		return 0, 0
	}
	cpu, memory, err := host.HostCapacity(ctx)
	if err != nil {
		return 0, 0
	}
	return cpu, usableHostMemory(memory)
}

// usableHostMemory floors daemon MemTotal to whole MiB so the host maximum
// can be stored. Allocation already works in MiB.
func usableHostMemory(memoryBytes int64) int64 {
	if memoryBytes <= 0 {
		return 0
	}
	return memoryBytes - memoryBytes%dockerhost.MemoryUnitBytes
}

// DockerLimits returns the dashboard limits of one plugin. Non-opt-in
// plugins report configurable false.
func (s *Service) DockerLimits(ctx context.Context, pluginID string, shared bool) (DockerLimitsView, error) {
	pluginRecord, err := s.GetSQLite(ctx, pluginID)
	if err != nil {
		return DockerLimitsView{}, err
	}
	return s.dockerLimitsOf(ctx, pluginRecord, shared)
}

func (s *Service) dockerLimitsOf(ctx context.Context, pluginRecord *PluginRecord, shared bool) (DockerLimitsView, error) {
	manifest := pluginRecord.Manifest()
	if manifest.Docker == nil || !manifest.Docker.Limits.Configurable {
		return DockerLimitsView{Configurable: false}, nil
	}
	policy, declared := manifest.DockerPolicy(pluginRecord.ID)
	if !declared {
		return DockerLimitsView{Configurable: false}, nil
	}
	cpu, memory, stored, err := s.loadDockerBudget(ctx, pluginRecord)
	if err != nil {
		return DockerLimitsView{}, err
	}
	hostCPU, hostMemory := s.hostCapacity(ctx)
	cpu, memory, changed := clampDockerBudget(cpu, memory, policy.MinimumCPU, policy.MinimumMemoryBytes, hostCPU, hostMemory)
	if stored && changed && s.database != nil {
		if err := s.storeDockerBudget(ctx, pluginRecord.ID, cpu, memory); err != nil {
			return DockerLimitsView{}, err
		}
	}
	return DockerLimitsView{
		Configurable: true,
		Minimum:      DockerLimitAmount{CPU: policy.MinimumCPU, MemoryBytes: policy.MinimumMemoryBytes},
		Allocated:    DockerLimitAmount{CPU: cpu, MemoryBytes: memory},
		Maximum:      DockerLimitAmount{CPU: hostCPU, MemoryBytes: hostMemory},
		Shared:       shared,
	}, nil
}

// PutDockerLimits stores a new plugin budget and applies it in place.
func (s *Service) PutDockerLimits(ctx context.Context, pluginID string, update DockerBudgetUpdate, shared bool) (DockerLimitsView, error) {
	pluginRecord, err := s.GetSQLite(ctx, pluginID)
	if err != nil {
		return DockerLimitsView{}, err
	}
	manifest := pluginRecord.Manifest()
	if manifest.Docker == nil || !manifest.Docker.Limits.Configurable {
		return DockerLimitsView{}, fmt.Errorf("%w: plugin docker limits are not configurable", apierrors.ErrInvalidInput)
	}
	policy, _ := manifest.DockerPolicy(pluginRecord.ID)
	if math.IsNaN(update.CPU) || math.IsInf(update.CPU, 0) {
		return DockerLimitsView{}, fmt.Errorf("%w: cpu must be finite", apierrors.ErrInvalidInput)
	}
	if update.CPU < policy.MinimumCPU || update.MemoryBytes < policy.MinimumMemoryBytes {
		return DockerLimitsView{}, fmt.Errorf("%w: docker limits are below the plugin minimum", apierrors.ErrInvalidInput)
	}
	if math.Abs(update.CPU*10-math.Round(update.CPU*10)) > 1e-9 {
		return DockerLimitsView{}, fmt.Errorf("%w: cpu must use 0.1 steps", apierrors.ErrInvalidInput)
	}
	if update.MemoryBytes%dockerhost.MemoryUnitBytes != 0 {
		return DockerLimitsView{}, fmt.Errorf("%w: memory_bytes must be a whole number of MiB", apierrors.ErrInvalidInput)
	}
	hostCPU, hostMemory := s.hostCapacity(ctx)
	if hostCPU <= 0 || hostMemory <= 0 {
		return DockerLimitsView{}, fmt.Errorf("%w: docker host capacity is unknown", apierrors.ErrInvalidInput)
	}
	if update.CPU > hostCPU+1e-9 || update.MemoryBytes > hostMemory {
		return DockerLimitsView{}, fmt.Errorf("%w: docker limits exceed the host capacity", apierrors.ErrInvalidInput)
	}
	allocated, err := dockerhost.AllocateContainers(update.CPU, update.MemoryBytes, policy.Allocation)
	if err != nil {
		return DockerLimitsView{}, fmt.Errorf("%w: %s", apierrors.ErrInvalidInput, err.Error())
	}
	policy.HostCPU = hostCPU
	policy.HostMemoryBytes = hostMemory
	policy.BudgetCPU = update.CPU
	policy.BudgetMemoryBytes = update.MemoryBytes
	policy.Allocated = allocated
	policy.Directives.CPULimit = update.CPU
	policy.Directives.MemoryLimitMB = int(update.MemoryBytes >> 20)
	unlock, err := s.lockDockerBudget(ctx, pluginID)
	if err != nil {
		return DockerLimitsView{}, err
	}
	defer unlock()
	// Apply live container limits before persisting so a failed update keeps
	// the previously stored budget.
	if host := s.dockerHost(); host != nil {
		if err := host.ApplyResources(ctx, policy); err != nil {
			return DockerLimitsView{}, err
		}
	}
	if err := s.storeDockerBudget(ctx, pluginID, update.CPU, update.MemoryBytes); err != nil {
		return DockerLimitsView{}, err
	}
	return DockerLimitsView{
		Configurable: true,
		Minimum:      DockerLimitAmount{CPU: policy.MinimumCPU, MemoryBytes: policy.MinimumMemoryBytes},
		Allocated:    DockerLimitAmount{CPU: update.CPU, MemoryBytes: update.MemoryBytes},
		Maximum:      DockerLimitAmount{CPU: hostCPU, MemoryBytes: hostMemory},
		Shared:       shared,
	}, nil
}

func (s *Service) lockDockerBudget(ctx context.Context, pluginID string) (func(), error) {
	if s.locks == nil {
		return func() {}, nil
	}
	return s.locks.acquire(ctx, pluginID, "\x00docker-budget", 15*time.Minute)
}
