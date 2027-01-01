package luaplugin

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"gorm.io/gorm/clause"
)

type stubDocker struct {
	cpu    float64
	memory int64
}

func (stubDocker) Ensure(context.Context, dockerhost.Policy, string, dockerhost.ContainerSpec) (dockerhost.Status, error) {
	return dockerhost.Status{}, nil
}
func (stubDocker) Compose(context.Context, dockerhost.Policy, string, dockerhost.ProjectSpec) (dockerhost.ProjectStatus, error) {
	return dockerhost.ProjectStatus{}, nil
}
func (stubDocker) Status(context.Context, dockerhost.Policy, string) (any, error) { return nil, nil }
func (stubDocker) List(context.Context, dockerhost.Policy) ([]dockerhost.Status, error) {
	return nil, nil
}
func (stubDocker) Start(context.Context, dockerhost.Policy, string) (any, error) { return nil, nil }
func (stubDocker) Stop(context.Context, dockerhost.Policy, string, int) (any, error) {
	return nil, nil
}
func (stubDocker) Remove(context.Context, dockerhost.Policy, string, bool) error { return nil }
func (stubDocker) Logs(context.Context, dockerhost.Policy, string, int) (string, error) {
	return "", nil
}
func (stubDocker) PutBlob(context.Context, dockerhost.Policy, string, string, io.Reader, int64) error {
	return nil
}
func (stubDocker) RunCommand(context.Context, dockerhost.Policy, string, []string, dockerhost.CommandOptions) (dockerhost.CommandResult, error) {
	return dockerhost.CommandResult{}, nil
}
func (stubDocker) Wait(context.Context, dockerhost.Policy, string, int, time.Duration) (any, error) {
	return nil, nil
}
func (stubDocker) OpenHTTP(dockerhost.Policy, string, int, time.Duration) (dockerhost.ContainerHTTP, error) {
	return dockerhost.ContainerHTTP{}, nil
}
func (stubDocker) ContainerEnvironment(context.Context, dockerhost.Policy, string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (stubDocker) Connection(context.Context) (dockerhost.ConnectionSettings, error) {
	return dockerhost.ConnectionSettings{Endpoint: "fake://docker"}, nil
}
func (stubDocker) Refresh(dockerhost.Policy, bool)            {}
func (stubDocker) StopPlugin(context.Context, string) error   { return nil }
func (stubDocker) RemovePlugin(context.Context, string) error { return nil }
func (stub stubDocker) HostCapacity(context.Context) (float64, int64, error) {
	return stub.cpu, stub.memory, nil
}
func (stubDocker) GPUCapable(context.Context) (bool, error)                { return false, nil }
func (stubDocker) ApplyResources(context.Context, dockerhost.Policy) error { return nil }

func installBudgetPlugin(t *testing.T, source string) (*Service, *PluginRecord) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	service.SetDocker(stubDocker{cpu: 8, memory: 16 << 30})
	record, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return service, record
}

func TestDockerBudgetDefaultsAndPersists(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	limits, err := service.DockerLimits(ctx, plugin.ID, false)
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	if !limits.Configurable || limits.Allocated.CPU != 8 || limits.Allocated.MemoryBytes != 16<<30 {
		t.Fatalf("default limits = %+v", limits)
	}
	if limits.Maximum.CPU != 8 || limits.Maximum.MemoryBytes != 16<<30 {
		t.Fatalf("maximum = %+v", limits.Maximum)
	}
	saved, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 4, MemoryBytes: 8 << 30}, true)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	if saved.Allocated.CPU != 4 || saved.Allocated.MemoryBytes != 8<<30 || !saved.Shared {
		t.Fatalf("saved = %+v", saved)
	}
	row, err := query.First[record.PluginDockerBudget](ctx, service.database, clause.Eq{Column: "plugin_id", Value: plugin.ID})
	if err != nil {
		t.Fatalf("row: %v", err)
	}
	if row.CPUMillicores != 4000 || row.MemoryBytes != 8<<30 {
		t.Fatalf("stored = %+v", row)
	}
	policy, declared, err := service.DockerPolicy(ctx, plugin.ID)
	if err != nil || !declared {
		t.Fatalf("policy: %v declared=%v", err, declared)
	}
	if policy.Allocated["egress"].MemoryLimitMB != 128 {
		t.Fatalf("egress = %+v", policy.Allocated["egress"])
	}
}

func TestDockerBudgetRejectsHostCapacityAndMinimum(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 9, MemoryBytes: 8 << 30}, false); err == nil {
		t.Fatal("cpu above host succeeded")
	}
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 4, MemoryBytes: 32 << 30}, false); err == nil {
		t.Fatal("memory above host succeeded")
	}
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 1, MemoryBytes: 1 << 30}, false); err == nil {
		t.Fatal("budget below minimum succeeded")
	}
}

func TestDockerBudgetFloorsHostMemoryToMebibytes(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	service.SetDocker(stubDocker{cpu: 8, memory: (16 << 30) + 512})
	limits, err := service.DockerLimits(context.Background(), plugin.ID, false)
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	if limits.Maximum.MemoryBytes != 16<<30 {
		t.Fatalf("maximum memory = %d, want %d", limits.Maximum.MemoryBytes, 16<<30)
	}
	if _, err := service.PutDockerLimits(context.Background(), plugin.ID, DockerBudgetUpdate{CPU: 8, MemoryBytes: 16 << 30}, false); err != nil {
		t.Fatalf("put host mebibytes: %v", err)
	}
}

func TestDockerBudgetClampsAfterHostShrink(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 8, MemoryBytes: 16 << 30}, false); err != nil {
		t.Fatalf("put: %v", err)
	}
	service.SetDocker(stubDocker{cpu: 6, memory: 12 << 30})
	limits, err := service.DockerLimits(ctx, plugin.ID, false)
	if err != nil {
		t.Fatalf("limits: %v", err)
	}
	if limits.Allocated.CPU != 6 || limits.Allocated.MemoryBytes != 12<<30 {
		t.Fatalf("clamped = %+v", limits.Allocated)
	}
}

func TestCeilingPluginRejectsDockerLimitsPut(t *testing.T) {
	service, plugin := installBudgetPlugin(t, ceilingDockerPlugin)
	if _, err := service.PutDockerLimits(context.Background(), plugin.ID, DockerBudgetUpdate{CPU: 1, MemoryBytes: 64 << 20}, false); err == nil {
		t.Fatal("ceiling plugin accepted a budget")
	}
	limits, err := service.DockerLimits(context.Background(), plugin.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if limits.Configurable {
		t.Fatal("ceiling plugin reported configurable")
	}
}

func TestDockerPolicyCallSitesUseBudgetHelper(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 4, MemoryBytes: 8 << 30}, false); err != nil {
		t.Fatalf("put: %v", err)
	}
	policy, _, err := service.DockerPolicy(ctx, plugin.ID)
	if err != nil {
		t.Fatal(err)
	}
	policies, err := service.DockerPolicies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range policies {
		if item.PluginID == plugin.ID {
			found = true
			if item.BudgetCPU != 4 || item.Allocated["llama-cpp-1"].MemoryLimitMB == 0 {
				t.Fatalf("DockerPolicies skipped the helper: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("plugin missing from DockerPolicies")
	}
	if policy.BudgetMemoryBytes != 8<<30 {
		t.Fatalf("DockerPolicy budget = %d", policy.BudgetMemoryBytes)
	}
}

func TestTwoProvidersShareOnePluginBudget(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 5, MemoryBytes: 10 << 30}, true); err != nil {
		t.Fatalf("put: %v", err)
	}
	first, err := service.DockerLimits(ctx, plugin.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.DockerLimits(ctx, plugin.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if first.Allocated != second.Allocated || !first.Shared || !second.Shared {
		t.Fatalf("shared budgets differ: %+v vs %+v", first, second)
	}
}

type failingApplyDocker struct {
	stubDocker
	err error
}

func (host failingApplyDocker) ApplyResources(context.Context, dockerhost.Policy) error {
	return host.err
}

func TestPutDockerLimitsDoesNotPersistWhenApplyFails(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	ctx := context.Background()
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 6, MemoryBytes: 12 << 30}, false); err != nil {
		t.Fatalf("seed put: %v", err)
	}
	service.SetDocker(failingApplyDocker{stubDocker: stubDocker{cpu: 8, memory: 16 << 30}, err: context.DeadlineExceeded})
	if _, err := service.PutDockerLimits(ctx, plugin.ID, DockerBudgetUpdate{CPU: 4, MemoryBytes: 8 << 30}, false); err == nil {
		t.Fatal("expected apply failure")
	}
	row, err := query.First[record.PluginDockerBudget](ctx, service.database, clause.Eq{Column: "plugin_id", Value: plugin.ID})
	if err != nil {
		t.Fatalf("row: %v", err)
	}
	if row.CPUMillicores != 6000 || row.MemoryBytes != 12<<30 {
		t.Fatalf("failed apply overwrote budget: %+v", row)
	}
}

func TestPutDockerLimitsRejectsNonFiniteCPU(t *testing.T) {
	service, plugin := installBudgetPlugin(t, configurableDockerPlugin)
	nan := 0.0
	nan = nan / nan
	if _, err := service.PutDockerLimits(context.Background(), plugin.ID, DockerBudgetUpdate{CPU: nan, MemoryBytes: 8 << 30}, false); err == nil {
		t.Fatal("expected NaN cpu to fail")
	}
}

func TestLuaLockRejectsNullByte(t *testing.T) {
	source := `
local plugin = require("plugin")
plugin.manifest { id = "test/lock-null", name = "Lock", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("locknull", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	service, record := installBudgetPlugin(t, source)
	t.Cleanup(service.Close)
	stateErr := service.run(callSpec{ctx: context.Background(), record: record, providerKey: "locknull", kind: kindRequest, timeout: 5 * time.Second}, func(inv *invocation) error {
		L := inv.sb.L
		fn, err := L.LoadString(`local ctx = ...; ctx:lock("\0docker-budget", "5s", function() end)`)
		if err != nil {
			return err
		}
		L.Push(fn)
		L.Push(inv.ctxValue())
		return L.PCall(1, 0, nil)
	})
	if stateErr == nil || !strings.Contains(stateErr.Error(), "null bytes") {
		t.Fatalf("ctx:lock null byte err = %v", stateErr)
	}
}
