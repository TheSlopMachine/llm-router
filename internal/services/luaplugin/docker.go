package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// DockerHost is the Docker surface the plugin runtime calls.
type DockerHost interface {
	Ensure(ctx context.Context, policy dockerhost.Policy, key string, spec dockerhost.ContainerSpec) (dockerhost.Status, error)
	Compose(ctx context.Context, policy dockerhost.Policy, key string, project dockerhost.ProjectSpec) (dockerhost.ProjectStatus, error)
	Status(ctx context.Context, policy dockerhost.Policy, text string) (any, error)
	List(ctx context.Context, policy dockerhost.Policy) ([]dockerhost.Status, error)
	Start(ctx context.Context, policy dockerhost.Policy, text string) (any, error)
	Stop(ctx context.Context, policy dockerhost.Policy, text string, timeoutSeconds int) (any, error)
	Remove(ctx context.Context, policy dockerhost.Policy, text string, volumes bool) error
	Logs(ctx context.Context, policy dockerhost.Policy, text string, tail int) (string, error)
	PutBlob(ctx context.Context, policy dockerhost.Policy, text, targetPath string, content io.Reader, size int64) error
	RunCommand(ctx context.Context, policy dockerhost.Policy, text string, command []string, options dockerhost.CommandOptions) (dockerhost.CommandResult, error)
	Wait(ctx context.Context, policy dockerhost.Policy, text string, port int, timeout time.Duration) (any, error)
	OpenHTTP(policy dockerhost.Policy, text string, port int, timeout time.Duration) (dockerhost.ContainerHTTP, error)
	ContainerEnvironment(ctx context.Context, policy dockerhost.Policy, text string) (map[string]string, error)
	Connection(ctx context.Context) (dockerhost.ConnectionSettings, error)
	Refresh(policy dockerhost.Policy, pullTags bool)
	StopPlugin(ctx context.Context, pluginID string) error
	RemovePlugin(ctx context.Context, pluginID string) error
	HostCapacity(ctx context.Context) (cpu float64, memoryBytes int64, err error)
	GPUCapable(ctx context.Context) (bool, error)
	ApplyResources(ctx context.Context, policy dockerhost.Policy) error
}

var _ DockerHost = (*dockerhost.Service)(nil)

// Docker call bounds.
const (
	defaultDockerWait     = 60 * time.Second
	maxDockerWait         = 15 * time.Minute
	defaultDockerExec     = 60 * time.Second
	defaultStopTimeout    = 10 * time.Second
	maxStopTimeout        = 5 * time.Minute
	defaultLogTail        = 200
	maxLogTail            = 10000
	preparingRetryAfter   = 30 * time.Second
	defaultParkExitPeriod = 5 * time.Minute
)

// dockerError turns a Docker fault into a typed error.
func dockerError(fault *dockerhost.Fault) *luaerror.Error {
	status := fault.Status()
	code := luaerror.CodeUpstream
	switch status {
	case 503:
		code = luaerror.CodeUnavailable
	case 504:
		code = luaerror.CodeTimeout
	}
	result := &luaerror.Error{Code: code, Status: status, Source: luaerror.SourceDocker, Reason: fault.Reason, Message: fault.Message}
	if fault.Reason == dockerhost.ReasonPreparing {
		result.WithRetryAfter(preparingRetryAfter)
	}
	return result
}

// dockerTarget is a container handle or a compose project handle.
type dockerTarget struct {
	inv     *invocation
	key     string
	service string
	spec    *dockerhost.ContainerSpec
	project *dockerhost.ProjectSpec
}

func (target *dockerTarget) text() string {
	if target.service != "" {
		return target.key + "/" + target.service
	}
	return target.key
}

func (inv *invocation) dockerPolicy(L *lua.LState) (DockerHost, dockerhost.Policy) {
	service := inv.service.dockerHost()
	if service == nil {
		luaerror.Raise(L, dockerError(&dockerhost.Fault{Reason: dockerhost.ReasonUnconfigured, Message: "docker is not available in this router"}))
	}
	policy, declared, err := inv.service.effectiveDockerPolicy(inv.ctx, inv.record)
	if err != nil {
		inv.dockerFailure(L, "ctx.docker", err)
	}
	if !declared {
		L.RaiseError("ctx.docker: the manifest declares no docker table")
	}
	if inv.kind != kindLifecycle {
		if err := inv.service.lifecycle.await(inv.ctx, inv.record.ID); err != nil {
			luaerror.Raise(L, inv.lockError(err))
		}
	}
	return service, policy
}

// requireActive refuses to create or start containers while every
// provider of the plugin is disabled.
func (inv *invocation) requireActive(L *lua.LState) {
	idle, err := inv.service.pluginIdle(inv.ctx, inv.record)
	if err != nil {
		inv.fail(L, "ctx.docker", err)
	}
	if idle {
		luaerror.Raise(L, dockerError(&dockerhost.Fault{Reason: dockerhost.ReasonProviderDisabled, Message: "every provider of this plugin is disabled"}))
	}
}

func (inv *invocation) dockerFailure(L *lua.LState, caller string, err error) {
	if inv.ctx.Err() != nil {
		luaerror.Raise(L, inv.lockError(inv.ctx.Err()))
	}
	var specError *dockerhost.SpecError
	if errors.As(err, &specError) {
		L.RaiseError("%s: %s", caller, specError.Message)
	}
	if fault, ok := dockerhost.AsFault(err); ok {
		luaerror.Raise(L, dockerError(fault))
	}
	luaerror.Raise(L, dockerError(&dockerhost.Fault{Reason: dockerhost.ReasonDaemonError, Message: err.Error(), Cause: err}))
}

// readContainerSpec reads a contract container spec. Its image names a
// manifest docker.images entry and becomes that pinned reference.
func (inv *invocation) readContainerSpec(L *lua.LState, value lua.LValue, caller string, compose bool) dockerhost.ContainerSpec {
	fields := pluginspec.ContainerSpec.Names()
	if !compose {
		fields = slices.DeleteFunc(fields, func(name string) bool { return name == "depends_on" })
	}
	options := luavalue.CheckOptions(L, value, caller, fields...)
	spec := dockerhost.ContainerSpec{
		Image: options.String("image", ""), Build: options.String("build", ""),
		Command: options.StringList("command"), Entrypoint: options.StringList("entrypoint"),
		Environment: options.StringMap("environment"), WorkingDirectory: options.String("working_directory", ""),
		User: options.String("user", ""), Files: options.StringMap("files"),
		ReadOnly: options.Bool("read_only", false), ProxyProvider: options.String("proxy_provider", ""),
		CPULimit: options.Number("cpu", 0, 0, 64), GPUs: options.Integer("gpus", 0, 0, 16),
	}
	spec.Volumes, spec.ReadOnlyVolumes = readVolumeMounts(L, options.Get("volumes"), caller+": volumes")
	if docker := inv.record.Manifest().Docker; docker != nil && docker.Limits.Configurable {
		if options.Has("memory") || options.Has("cpu") {
			L.RaiseError("%s: memory and cpu come from the plugin allocation", caller)
		}
	}
	if (spec.Image == "") == (spec.Build == "") {
		L.RaiseError("%s: set exactly one of image and build", caller)
	}
	if spec.Image != "" {
		docker := inv.record.Manifest().Docker
		reference, declared := "", false
		if docker != nil {
			reference, declared = docker.Images[spec.Image]
		}
		if !declared {
			options.Fail("image", "must name an image of the manifest docker.images")
		}
		spec.Image = reference
	}
	if ports := options.TableField("ports"); ports != nil {
		for i := 1; i <= ports.Len(); i++ {
			port, ok := ports.RawGetInt(i).(lua.LNumber)
			if !ok || port < 1 || port > 65535 || float64(port) != float64(int(port)) {
				options.Fail("ports", "must hold TCP port numbers")
			}
			spec.Ports = append(spec.Ports, int(port))
		}
	}
	switch restart := options.String("restart", dockerhost.RestartNo); restart {
	case dockerhost.RestartNo, dockerhost.RestartOnFailure:
		spec.Restart = restart
	default:
		options.Fail("restart", "must be \"no\" or \"on_failure\"")
	}
	if options.Has("memory") {
		spec.MemoryLimitMB = int(options.Size("memory", 0, 16<<20, 64<<30) >> 20)
	}
	if options.Has("shm") {
		spec.ShmSizeMB = int(options.Size("shm", 0, 1<<20, 64<<30) >> 20)
	}
	if health := options.TableField("health"); health != nil {
		healthOptions := luavalue.CheckOptions(L, health, caller+": health", pluginspec.ContainerHealth.Names()...)
		spec.Health = &dockerhost.HealthSpec{
			Command:            healthOptions.StringList("command"),
			IntervalSeconds:    healthOptions.Duration("interval", 10*time.Second, time.Second, time.Hour).Seconds(),
			TimeoutSeconds:     healthOptions.Duration("timeout", 5*time.Second, time.Second, time.Hour).Seconds(),
			StartPeriodSeconds: healthOptions.Duration("start_period", 0, 0, time.Hour).Seconds(),
			Retries:            healthOptions.Integer("retries", 3, 1, 100),
		}
		if len(spec.Health.Command) == 0 {
			healthOptions.Fail("command", "is required")
		}
	}
	if compose {
		switch dependencies := options.Get("depends_on").(type) {
		case *lua.LNilType:
		case *lua.LTable:
			spec.DependsOn = map[string]string{}
			if dependencies.Len() > 0 {
				for _, name := range luavalue.StringArray(L, dependencies, caller+": depends_on") {
					spec.DependsOn[name] = dockerhost.ConditionStarted
				}
			} else {
				dependencies.ForEach(func(key, condition lua.LValue) {
					name, nameOK := key.(lua.LString)
					text, textOK := condition.(lua.LString)
					if !nameOK || !textOK || (text != "started" && text != "healthy") {
						L.RaiseError("%s: depends_on maps names to \"started\" or \"healthy\"", caller)
					}
					if text == "healthy" {
						spec.DependsOn[string(name)] = dockerhost.ConditionHealthy
					} else {
						spec.DependsOn[string(name)] = dockerhost.ConditionStarted
					}
				})
			}
		default:
			options.Fail("depends_on", "must be a list of names or a table of conditions")
		}
	}
	return spec
}

// dockerValue builds ctx.docker.
func (inv *invocation) dockerValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	table.RawSetString("container", L.NewFunction(func(L *lua.LState) int {
		key := L.CheckString(2)
		if !dockerhost.ValidKey(key) {
			L.ArgError(2, "container keys match ^[a-z0-9][a-z0-9_-]{0,31}$")
		}
		spec := inv.readContainerSpec(L, L.Get(3), "ctx.docker:container("+key+")", false)
		L.Push((&dockerTarget{inv: inv, key: key, spec: &spec}).value(L))
		return 1
	}))
	table.RawSetString("compose", L.NewFunction(func(L *lua.LState) int {
		key := L.CheckString(2)
		if !dockerhost.ValidKey(key) {
			L.ArgError(2, "project keys match ^[a-z0-9][a-z0-9_-]{0,31}$")
		}
		project := inv.readProject(L, L.Get(3), "ctx.docker:compose("+key+")")
		L.Push((&dockerTarget{inv: inv, key: key, project: &project}).value(L))
		return 1
	}))
	table.RawSetString("list", L.NewFunction(func(L *lua.LState) int {
		service, policy := inv.dockerPolicy(L)
		statuses, err := service.List(inv.ctx, policy)
		if err != nil {
			inv.dockerFailure(L, "ctx.docker:list", err)
		}
		rows := L.CreateTable(len(statuses), 0)
		for _, status := range statuses {
			rows.Append(statusValue(L, status))
		}
		L.Push(rows)
		return 1
	}))
	table.RawSetString("allocation", L.NewFunction(func(L *lua.LState) int {
		service, policy := inv.dockerPolicy(L)
		gpu, err := service.GPUCapable(inv.ctx)
		if err != nil {
			inv.dockerFailure(L, "ctx.docker:allocation", err)
		}
		containers := L.NewTable()
		for key, allocated := range policy.Allocated {
			row := L.NewTable()
			row.RawSetString("cpu", lua.LNumber(allocated.CPU))
			row.RawSetString("memory_bytes", lua.LNumber(allocated.MemoryBytes))
			containers.RawSetString(key, row)
		}
		result := L.NewTable()
		result.RawSetString("gpu", lua.LBool(gpu))
		result.RawSetString("containers", containers)
		L.Push(result)
		return 1
	}))
	table.RawSetString("park_exit", L.NewFunction(func(L *lua.LState) int {
		cooldown := defaultParkExitPeriod
		if L.Get(2) != lua.LNil {
			parsed, err := luavalue.DurationValue(L.Get(2))
			if err != nil || parsed < time.Second || parsed > 24*time.Hour {
				L.ArgError(2, "cooldown must be from 1s to 1d")
			}
			cooldown = parsed
		}
		inv.service.wiringMu.RLock()
		proxyService := inv.service.proxyService
		inv.service.wiringMu.RUnlock()
		if proxyService == nil || inv.instance == nil {
			L.Push(lua.LFalse)
			return 1
		}
		L.Push(lua.LBool(proxyService.ParkDockerExit(inv.instance.ID, cooldown)))
		return 1
	}))
	return luavalue.Freeze(L, table, "ctx.docker")
}

func (inv *invocation) readProject(L *lua.LState, value lua.LValue, caller string) dockerhost.ProjectSpec {
	options := luavalue.CheckOptions(L, value, caller, pluginspec.Compose.Names()...)
	if options.Has("yaml") {
		if options.Has("services") {
			L.RaiseError("%s: pass services or yaml, not both", caller)
		}
		variables := map[string]string{}
		if table := options.TableField("variables"); table != nil {
			table.ForEach(func(key, item lua.LValue) {
				name, ok := key.(lua.LString)
				if !ok {
					L.RaiseError("%s: variables need string names", caller)
				}
				switch typed := item.(type) {
				case lua.LString, lua.LNumber, lua.LBool:
					variables[string(name)] = typed.String()
				default:
					L.RaiseError("%s: variable %s must be a string, number or boolean", caller, string(name))
				}
			})
		}
		_, policy := inv.dockerPolicy(L)
		project, err := dockerhost.ParseCompose(options.String("yaml", ""), variables, policy)
		if err != nil {
			L.RaiseError("%s: %s", caller, err.Error())
		}
		return project
	}
	services := options.TableField("services")
	if services == nil {
		L.RaiseError("%s: services or yaml is required", caller)
	}
	project := dockerhost.ProjectSpec{Services: map[string]dockerhost.ContainerSpec{}}
	services.ForEach(func(key, item lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok || !dockerhost.ValidKey(string(name)) {
			L.RaiseError("%s: service names match ^[a-z0-9][a-z0-9_-]{0,31}$", caller)
		}
		project.Services[string(name)] = inv.readContainerSpec(L, item, caller+": services."+string(name), true)
	})
	return project
}

func statusValue(L *lua.LState, status dockerhost.Status) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("key", lua.LString(status.Key))
	if status.Service != "" {
		table.RawSetString("service", lua.LString(status.Service))
	}
	table.RawSetString("state", lua.LString(status.State))
	table.RawSetString("health", lua.LString(status.Health))
	table.RawSetString("exit_code", lua.LNumber(status.ExitCode))
	if status.StartedAt != "" {
		table.RawSetString("started_at", lua.LString(status.StartedAt))
	}
	if status.Image != "" {
		table.RawSetString("image", lua.LString(status.Image))
	}
	return table
}

// anyStatusValue renders a container or a project status.
func anyStatusValue(L *lua.LState, value any) lua.LValue {
	switch typed := value.(type) {
	case dockerhost.Status:
		return statusValue(L, typed)
	case dockerhost.ProjectStatus:
		table := L.NewTable()
		table.RawSetString("key", lua.LString(typed.Key))
		table.RawSetString("state", lua.LString(typed.State))
		services := L.NewTable()
		names := make([]string, 0, len(typed.Services))
		for name := range typed.Services {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			services.RawSetString(name, statusValue(L, typed.Services[name]))
		}
		table.RawSetString("services", services)
		return table
	}
	return luavalue.FromGo(L, value)
}

const dockerTargetMetatableKey = "luaplugin.docker_target"

func checkTarget(L *lua.LState) *dockerTarget {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if target, ok := userdata.Value.(*dockerTarget); ok {
			return target
		}
	}
	L.RaiseError("a container method needs the container: call it with ':'")
	return nil
}

func (target *dockerTarget) value(L *lua.LState) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = target
	metatable, ok := L.G.Registry.RawGetString(dockerTargetMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__index", dockerMethods(L))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(dockerTargetMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

// ensure makes the container or project match its spec.
func (target *dockerTarget) ensure(L *lua.LState) any {
	inv := target.inv
	service, policy := inv.dockerPolicy(L)
	inv.requireActive(L)
	switch {
	case target.spec != nil:
		status, err := service.Ensure(inv.ctx, policy, target.key, *target.spec)
		if err != nil {
			inv.dockerFailure(L, "container:ensure", err)
		}
		return status
	case target.project != nil:
		status, err := service.Compose(inv.ctx, policy, target.key, *target.project)
		if err != nil {
			inv.dockerFailure(L, "project:ensure", err)
		}
		return status
	}
	L.RaiseError("container:ensure: a service handle of a project is ensured through its project")
	return nil
}

func stateOf(value any) string {
	switch typed := value.(type) {
	case dockerhost.Status:
		return typed.State
	case dockerhost.ProjectStatus:
		return typed.State
	}
	return ""
}

func dockerMethods(L *lua.LState) *lua.LTable {
	methods := L.NewTable()
	set := func(name string, function func(target *dockerTarget, L *lua.LState) int) {
		methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			return function(checkTarget(L), L)
		}))
	}
	waitOptions := func(L *lua.LState, index int, caller string) (int, time.Duration) {
		options := luavalue.CheckOptions(L, L.Get(index), caller, "port", "timeout")
		return options.Integer("port", 0, 0, 65535), options.Duration("timeout", defaultDockerWait, time.Second, maxDockerWait)
	}
	set("ensure", func(target *dockerTarget, L *lua.LState) int {
		L.Push(anyStatusValue(L, target.ensure(L)))
		return 1
	})
	set("up", func(target *dockerTarget, L *lua.LState) int {
		port, timeout := waitOptions(L, 2, "container:up")
		inv := target.inv
		status := target.ensure(L)
		if stateOf(status) == dockerhost.StatePreparing {
			luaerror.Raise(L, dockerError(&dockerhost.Fault{Reason: dockerhost.ReasonPreparing, Message: "the image is still preparing"}))
		}
		service, policy := inv.dockerPolicy(L)
		if _, err := service.Start(inv.ctx, policy, target.text()); err != nil {
			inv.dockerFailure(L, "container:up", err)
		}
		waited, err := service.Wait(inv.ctx, policy, target.text(), port, timeout)
		if err != nil {
			inv.dockerFailure(L, "container:up", err)
		}
		L.Push(anyStatusValue(L, waited))
		return 1
	})
	set("start", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		service, policy := inv.dockerPolicy(L)
		inv.requireActive(L)
		status, err := service.Start(inv.ctx, policy, target.text())
		if err != nil {
			inv.dockerFailure(L, "container:start", err)
		}
		L.Push(anyStatusValue(L, status))
		return 1
	})
	set("stop", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		options := luavalue.CheckOptions(L, L.Get(2), "container:stop", "timeout")
		timeout := options.Duration("timeout", defaultStopTimeout, 0, maxStopTimeout)
		service, policy := inv.dockerPolicy(L)
		status, err := service.Stop(inv.ctx, policy, target.text(), int(timeout/time.Second))
		if err != nil {
			inv.dockerFailure(L, "container:stop", err)
		}
		L.Push(anyStatusValue(L, status))
		return 1
	})
	set("remove", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		options := luavalue.CheckOptions(L, L.Get(2), "container:remove", "volumes")
		service, policy := inv.dockerPolicy(L)
		if err := service.Remove(inv.ctx, policy, target.text(), options.Bool("volumes", false)); err != nil {
			inv.dockerFailure(L, "container:remove", err)
		}
		return 0
	})
	set("status", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		service, policy := inv.dockerPolicy(L)
		status, err := service.Status(inv.ctx, policy, target.text())
		if err != nil {
			inv.dockerFailure(L, "container:status", err)
		}
		L.Push(anyStatusValue(L, status))
		return 1
	})
	set("wait", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		port, timeout := waitOptions(L, 2, "container:wait")
		service, policy := inv.dockerPolicy(L)
		status, err := service.Wait(inv.ctx, policy, target.text(), port, timeout)
		if err != nil {
			inv.dockerFailure(L, "container:wait", err)
		}
		L.Push(anyStatusValue(L, status))
		return 1
	})
	set("exec", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		command := luavalue.StringArray(L, L.CheckTable(2), "container:exec: command")
		options := luavalue.CheckOptions(L, L.Get(3), "container:exec", "timeout", "environment", "user", "working_directory", "stdin")
		commandOptions := dockerhost.CommandOptions{
			Timeout:          options.Duration("timeout", defaultDockerExec, time.Second, maxDockerWait),
			Environment:      options.StringMap("environment"),
			User:             options.String("user", ""),
			WorkingDirectory: options.String("working_directory", ""),
		}
		if options.Has("stdin") {
			stdin := options.String("stdin", "")
			commandOptions.Stdin = &stdin
		}
		service, policy := inv.dockerPolicy(L)
		result, err := service.RunCommand(inv.ctx, policy, target.text(), command, commandOptions)
		if err != nil {
			inv.dockerFailure(L, "container:exec", err)
		}
		table := L.NewTable()
		table.RawSetString("exit_code", lua.LNumber(result.ExitCode))
		table.RawSetString("stdout", lua.LString(result.Stdout))
		table.RawSetString("stderr", lua.LString(result.Stderr))
		table.RawSetString("truncated", lua.LBool(result.Truncated))
		L.Push(table)
		return 1
	})
	set("logs", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		options := luavalue.CheckOptions(L, L.Get(2), "container:logs", "tail")
		service, policy := inv.dockerPolicy(L)
		text, err := service.Logs(inv.ctx, policy, target.text(), options.Integer("tail", defaultLogTail, 1, maxLogTail))
		if err != nil {
			inv.dockerFailure(L, "container:logs", err)
		}
		L.Push(lua.LString(text))
		return 1
	})
	set("put_blob", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		targetPath := L.CheckString(2)
		blob, ok := inv.blobFromValue(L, L.Get(3))
		if !ok {
			L.ArgError(3, "must be a blob handle")
		}
		service, policy := inv.dockerPolicy(L)
		reader, err := blob.Open()
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, err.Error()))
		}
		defer reader.Close()
		if err := service.PutBlob(inv.ctx, policy, target.text(), targetPath, reader, blob.Size()); err != nil {
			inv.dockerFailure(L, "container:put_blob", err)
		}
		return 0
	})
	set("http", func(target *dockerTarget, L *lua.LState) int {
		inv := target.inv
		port := L.CheckInt(2)
		if port < 1 || port > 65535 {
			L.ArgError(2, "port must be 1 to 65535")
		}
		service, policy := inv.dockerPolicy(L)
		opened, err := service.OpenHTTP(policy, target.text(), port, maxHTTPTimeout)
		if err != nil {
			inv.dockerFailure(L, "container:http", err)
		}
		base := inv.defaultClient().(*lua.LUserData).Value.(*httpClient)
		client := base.derive()
		client.container = &opened
		client.defaults = inv.mergeOptions(L, defaultRequestOptions(), L.Get(3), "container:http", false)
		L.Push(client.value())
		return 1
	})
	set("service", func(target *dockerTarget, L *lua.LState) int {
		if target.project == nil {
			L.RaiseError("container:service: only a compose project has services")
		}
		name := L.CheckString(2)
		if _, ok := target.project.Services[name]; !ok {
			L.ArgError(2, fmt.Sprintf("the project declares no service %q", name))
		}
		L.Push((&dockerTarget{inv: target.inv, key: target.key, service: name}).value(L))
		return 1
	})
	return methods
}

// DockerPolicies lists the Docker policies of every installed plugin, for
// the Docker sweep. A plugin without a Docker table, such as a 2.x plugin
// the router cannot read, is listed inactive with empty directives: it is
// still installed, and its objects stay.
func (s *Service) DockerPolicies(ctx context.Context) ([]dockerhost.Policy, error) {
	records, err := s.ListSQLite(ctx)
	if err != nil {
		return nil, err
	}
	policies := []dockerhost.Policy{}
	for _, pluginRecord := range records {
		policy, declared, err := s.effectiveDockerPolicy(ctx, pluginRecord)
		if err != nil {
			return nil, err
		}
		if !declared {
			policies = append(policies, dockerhost.Policy{PluginID: pluginRecord.ID, AllowHosts: pluginRecord.AllowHosts})
			continue
		}
		if !pluginRecord.Disabled && CheckAPI(pluginRecord.PluginAPI) == nil {
			idle, err := s.pluginIdle(ctx, pluginRecord)
			if err != nil {
				return nil, err
			}
			policy.Active = !idle
		}
		policies = append(policies, policy)
	}
	return policies, nil
}

// DockerPolicy returns the Docker policy of one installed plugin.
func (s *Service) DockerPolicy(ctx context.Context, pluginID string) (dockerhost.Policy, bool, error) {
	pluginRecord, err := s.GetSQLite(ctx, pluginID)
	if err != nil {
		return dockerhost.Policy{}, false, err
	}
	return s.effectiveDockerPolicy(ctx, pluginRecord)
}

// waitsForDocker reports whether a plugin must stay disabled: it declares
// docker and no Docker host is configured.
func (s *Service) waitsForDocker(ctx context.Context, manifest *Manifest) (bool, error) {
	if manifest.Docker == nil {
		return false, nil
	}
	service := s.dockerHost()
	if service == nil {
		return true, nil
	}
	connection, err := service.Connection(ctx)
	if err != nil {
		return false, fmt.Errorf("read docker connection: %w", err)
	}
	return connection.Endpoint == "", nil
}

// readVolumeMounts reads name to path, or name to { path, read_only }.
func readVolumeMounts(L *lua.LState, value lua.LValue, caller string) (map[string]string, map[string]bool) {
	if value == lua.LNil {
		return nil, nil
	}
	table, ok := value.(*lua.LTable)
	if !ok {
		L.RaiseError("%s must be a table", caller)
		return nil, nil
	}
	volumes := map[string]string{}
	readOnly := map[string]bool{}
	table.ForEach(func(key, item lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok {
			L.RaiseError("%s: keys must be strings", caller)
			return
		}
		switch typed := item.(type) {
		case lua.LString:
			volumes[string(name)] = string(typed)
		case *lua.LTable:
			options := luavalue.CheckOptions(L, typed, caller+"."+string(name), "path", "read_only")
			pathValue := options.String("path", "")
			if pathValue == "" {
				options.Fail("path", "is required")
			}
			volumes[string(name)] = pathValue
			if options.Bool("read_only", false) {
				readOnly[string(name)] = true
			}
		default:
			L.RaiseError("%s: value of %q must be a path or { path, read_only }", caller, string(name))
		}
	})
	if len(volumes) == 0 {
		return nil, nil
	}
	if len(readOnly) == 0 {
		return volumes, nil
	}
	return volumes, readOnly
}
