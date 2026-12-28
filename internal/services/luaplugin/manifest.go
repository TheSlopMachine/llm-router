package luaplugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/netguard"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// idPartPattern is one part of an "<owner>/<name>" id.
var idPartPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// declarationKeyPattern names providers, proxy sources and pages.
var declarationKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// dockerNamePattern names manifest images and builds.
var dockerNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

const maxIconBytes = 64 << 10

// ValidID reports whether id is "<owner>/<name>".
func ValidID(id string) bool {
	owner, name, ok := strings.Cut(id, "/")
	return ok && idPartPattern.MatchString(owner) && idPartPattern.MatchString(name)
}

// DockerManifest is the manifest docker table.
type DockerManifest struct {
	Images     map[string]string                 `json:"images"`
	Builds     map[string]dockerhost.BuildSource `json:"builds"`
	Limits     DockerLimits                      `json:"limits"`
	Allocation map[string]DockerAllocation       `json:"allocation,omitempty"`
}

// DockerLimits are the ceilings of the plugin's containers and builds.
// For an opt-in plugin, MemoryBytes and CPU are the default budget.
type DockerLimits struct {
	MemoryBytes  int64   `json:"memory_bytes"`
	CPU          float64 `json:"cpu"`
	Pids         int     `json:"pids"`
	Containers   int     `json:"containers"`
	GPUs         int     `json:"gpus"`
	ShmBytes     int64   `json:"shm_bytes"`
	Configurable bool    `json:"configurable,omitempty"`
}

// DockerAllocation is one allocation table entry: a standalone container,
// or a compose project with nested services.
type DockerAllocation struct {
	Memory   *DockerMemoryShare          `json:"memory,omitempty"`
	CPU      *DockerCPUShare             `json:"cpu,omitempty"`
	Services map[string]DockerAllocation `json:"services,omitempty"`
}

// DockerMemoryShare is the memory claim of one container.
type DockerMemoryShare struct {
	MinimumBytes int64   `json:"minimum_bytes"`
	Share        float64 `json:"share,omitempty"`
}

// DockerCPUShare is the CPU claim of one container.
type DockerCPUShare struct {
	Minimum float64 `json:"minimum"`
	Share   float64 `json:"share,omitempty"`
}

// Directives converts the table to the dockerhost policy shape.
func (docker *DockerManifest) Directives() dockerhost.Directives {
	images := make([]string, 0, len(docker.Images))
	for _, reference := range docker.Images {
		images = append(images, reference)
	}
	sort.Strings(images)
	builds := map[string]dockerhost.BuildSource{}
	for name, build := range docker.Builds {
		builds[name] = build
	}
	return dockerhost.Directives{
		Images:         images,
		Builds:         builds,
		MemoryLimitMB:  int(docker.Limits.MemoryBytes >> 20),
		CPULimit:       docker.Limits.CPU,
		PidsLimit:      docker.Limits.Pids,
		ContainerLimit: docker.Limits.Containers,
		GPULimit:       docker.Limits.GPUs,
		ShmLimitMB:     int(docker.Limits.ShmBytes >> 20),
	}
}

// Manifest is the plugin.manifest table of a plugin, or the
// library.manifest table of a library.
type Manifest struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	API         string            `json:"api"`
	Hosts       []string          `json:"hosts"`
	Unsafe      bool              `json:"unsafe"`
	Description string            `json:"description,omitempty"`
	License     string            `json:"license,omitempty"`
	Homepage    string            `json:"homepage,omitempty"`
	Icon        string            `json:"icon,omitempty"`
	Docker      *DockerManifest   `json:"docker,omitempty"`
	Libraries   map[string]string `json:"libraries,omitempty"`
	// Library marks a library.manifest.
	Library bool `json:"library,omitempty"`
}

func normalizeVersion(text string) (string, error) {
	version, err := ParseSemVer(text)
	if err != nil {
		return "", err
	}
	return version.String(), nil
}

// validateIcon checks an icon value.
func validateIcon(value string) error {
	if len(value) > maxIconBytes {
		return fmt.Errorf("icon is larger than 64 KiB")
	}
	if strings.HasPrefix(value, "data:image/") {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("icon must be an https URL or a data:image/ URI")
	}
	return nil
}

// readIncompatibleManifest reads identity fields from a manifest targeting
// another router API version without rejecting fields added in newer APIs.
func readIncompatibleManifest(table *lua.LTable, api string) (*Manifest, bool) {
	readString := func(key string) string {
		if value, ok := table.RawGetString(key).(lua.LString); ok {
			return string(value)
		}
		return ""
	}
	version, err := normalizeVersion(readString("version"))
	if err != nil {
		return nil, false
	}
	id := readString("id")
	if !ValidID(id) {
		return nil, false
	}
	name := readString("name")
	if name == "" || len(name) > 80 {
		return nil, false
	}
	return &Manifest{
		ID:          id,
		Name:        name,
		Version:     version,
		API:         api,
		Description: readString("description"),
		License:     readString("license"),
		Homepage:    readString("homepage"),
	}, true
}

// readManifest validates a manifest table. Every fault raises a crash
// that names the field. When metadataOnly is true, manifests declaring an
// incompatible API version return their identity fields leniently so newer
// plugin APIs with extra fields report structured incompatibility instead of
// parse errors.
func readManifest(L *lua.LState, value lua.LValue, library, metadataOnly bool) *Manifest {
	caller := "plugin.manifest"
	allowed := spec.Manifest.Names()
	if library {
		caller = "library.manifest"
		allowed = spec.LibraryManifest.Names()
	}
	table, ok := value.(*lua.LTable)
	if !ok {
		L.RaiseError("%s: expected a table", caller)
	}
	if metadataOnly && !library {
		if rawAPI, ok := table.RawGetString("api").(lua.LString); ok {
			if api, err := normalizeVersion(string(rawAPI)); err == nil && CheckAPI(api) != nil {
				if manifest, ok := readIncompatibleManifest(table, api); ok {
					return manifest
				}
			}
		}
	}
	options := luavalue.CheckOptions(L, table, caller, allowed...)
	manifest := &Manifest{Library: library}
	manifest.ID = options.String("id", "")
	if !ValidID(manifest.ID) {
		options.Fail("id", "must be <owner>/<name>, each part matching %s, got %q", idPartPattern.String(), manifest.ID)
	}
	if !library {
		manifest.Name = options.String("name", "")
		if manifest.Name == "" || len(manifest.Name) > 80 {
			options.Fail("name", "must be 1 to 80 bytes")
		}
	}
	version, err := normalizeVersion(options.String("version", ""))
	if err != nil {
		options.Fail("version", "%s", err.Error())
	}
	manifest.Version = version
	api, err := normalizeVersion(options.String("api", ""))
	if err != nil {
		options.Fail("api", "%s", err.Error())
	}
	manifest.API = api
	manifest.Description = options.String("description", "")
	manifest.License = options.String("license", "")
	manifest.Homepage = options.String("homepage", "")
	if manifest.Homepage != "" {
		if parsed, err := url.Parse(manifest.Homepage); err != nil || parsed.Scheme != "https" {
			options.Fail("homepage", "must be an https URL")
		}
	}
	if !library {
		hosts := options.StringList("hosts")
		if len(hosts) == 0 {
			options.Fail("hosts", "must list at least one host")
		}
		for _, host := range hosts {
			if host == "*" {
				manifest.Unsafe = true
				if len(hosts) > 1 {
					options.Fail("hosts", "\"*\" must be the only host")
				}
				continue
			}
			if err := netguard.ValidateAllowHost(host); err != nil {
				options.Fail("hosts", "%s", err.Error())
			}
		}
		manifest.Hosts = hosts
		manifest.Icon = options.String("icon", "")
		if manifest.Icon != "" {
			if err := validateIcon(manifest.Icon); err != nil {
				options.Fail("icon", "%s", err.Error())
			}
		}
		if docker := options.TableField("docker"); docker != nil {
			manifest.Docker = readDockerManifest(L, docker)
		}
	}
	if libraries := options.TableField("libraries"); libraries != nil {
		manifest.Libraries = map[string]string{}
		libraries.ForEach(func(key, rangeValue lua.LValue) {
			id, ok := key.(lua.LString)
			if !ok || !ValidID(string(id)) {
				options.Fail("libraries", "keys must be library ids, got %q", key.String())
			}
			text, ok := rangeValue.(lua.LString)
			if !ok {
				options.Fail("libraries", "range of %q must be a string", string(id))
			}
			if _, err := ParseVersionRange(string(text)); err != nil {
				options.Fail("libraries", "range of %q: %s", string(id), err.Error())
			}
			manifest.Libraries[string(id)] = string(text)
		})
	}
	return manifest
}

func readDockerManifest(L *lua.LState, table *lua.LTable) *DockerManifest {
	options := luavalue.CheckOptions(L, table, "plugin.manifest: docker", spec.DockerManifest.Names()...)
	docker := &DockerManifest{Images: map[string]string{}, Builds: map[string]dockerhost.BuildSource{}}
	for name, reference := range options.StringMap("images") {
		if !dockerNamePattern.MatchString(name) {
			options.Fail("images", "name %q must match %s", name, dockerNamePattern.String())
		}
		if reference == "" {
			options.Fail("images", "reference of %q must not be empty", name)
		}
		docker.Images[name] = reference
	}
	if len(docker.Images) > 32 {
		options.Fail("images", "may hold at most 32 images")
	}
	if builds := options.TableField("builds"); builds != nil {
		builds.ForEach(func(key, value lua.LValue) {
			name, ok := key.(lua.LString)
			if !ok || !dockerNamePattern.MatchString(string(name)) {
				options.Fail("builds", "name %q must match %s", key.String(), dockerNamePattern.String())
			}
			build := luavalue.CheckOptions(L, value, "plugin.manifest: docker.builds."+string(name), spec.DockerBuild.Names()...)
			source := dockerhost.BuildSource{URL: build.String("url", ""), Dockerfile: build.String("dockerfile", "Dockerfile")}
			parsed, err := url.Parse(source.URL)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
				build.Fail("url", "must be an https URL")
			}
			if strings.HasPrefix(source.Dockerfile, "/") || strings.Contains(source.Dockerfile, "..") {
				build.Fail("dockerfile", "must be a relative path inside the context")
			}
			docker.Builds[string(name)] = source
		})
	}
	if len(docker.Images) == 0 && len(docker.Builds) == 0 {
		options.Fail("images", "or builds must declare at least one image")
	}
	limits := luavalue.CheckOptions(L, options.Get("limits"), "plugin.manifest: docker.limits", spec.DockerLimits.Names()...)
	if !limits.Has("memory") {
		limits.Fail("memory", "is required")
	}
	if !limits.Has("cpu") {
		limits.Fail("cpu", "is required")
	}
	docker.Limits = DockerLimits{
		MemoryBytes:  limits.Size("memory", 0, 16<<20, 64<<30),
		CPU:          limits.Number("cpu", 0, 0.1, 64),
		Pids:         limits.Integer("pids", 256, 16, 8192),
		Containers:   limits.Integer("containers", 4, 1, 32),
		GPUs:         limits.Integer("gpus", 0, 0, 16),
		ShmBytes:     limits.Size("shm", 64<<20, 1<<20, 64<<30),
		Configurable: limits.Bool("configurable", false),
	}
	if allocation := options.TableField("allocation"); allocation != nil {
		docker.Allocation = readDockerAllocation(L, allocation, "plugin.manifest: docker.allocation")
	}
	if err := validateDockerAllocation(docker); err != nil {
		options.Fail("allocation", "%s", err.Error())
	}
	return docker
}

func readDockerAllocation(L *lua.LState, table *lua.LTable, caller string) map[string]DockerAllocation {
	allocation := map[string]DockerAllocation{}
	table.ForEach(func(key, value lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok || !dockerhost.ValidKey(string(name)) {
			L.RaiseError("%s: keys must match %s, got %q", caller, dockerNamePattern.String(), key.String())
		}
		allocation[string(name)] = readDockerAllocationEntry(L, value, caller+"."+string(name), true)
	})
	return allocation
}

func readDockerAllocationEntry(L *lua.LState, value lua.LValue, caller string, allowServices bool) DockerAllocation {
	options := luavalue.CheckOptions(L, value, caller, spec.DockerAllocation.Names()...)
	entry := DockerAllocation{}
	if options.Has("services") {
		if !allowServices {
			options.Fail("services", "is only valid on a compose project key")
		}
		if options.Has("memory") || options.Has("cpu") {
			L.RaiseError("%s: a compose project lists services, not memory or cpu", caller)
		}
		services := options.TableField("services")
		if services == nil || countTable(services) == 0 {
			options.Fail("services", "must list at least one service")
		}
		entry.Services = map[string]DockerAllocation{}
		services.ForEach(func(key, item lua.LValue) {
			name, ok := key.(lua.LString)
			if !ok || !dockerhost.ValidKey(string(name)) {
				L.RaiseError("%s.services: keys must match %s, got %q", caller, dockerNamePattern.String(), key.String())
			}
			entry.Services[string(name)] = readDockerAllocationEntry(L, item, caller+".services."+string(name), false)
		})
		if len(entry.Services) == 0 {
			options.Fail("services", "must list at least one service")
		}
		return entry
	}
	if !options.Has("memory") {
		options.Fail("memory", "is required")
	}
	if !options.Has("cpu") {
		options.Fail("cpu", "is required")
	}
	entry.Memory = readDockerMemoryShare(L, options.Get("memory"), caller+".memory")
	entry.CPU = readDockerCPUShare(L, options.Get("cpu"), caller+".cpu")
	return entry
}

func countTable(table *lua.LTable) int {
	count := 0
	table.ForEach(func(_, _ lua.LValue) { count++ })
	return count
}

func readDockerMemoryShare(L *lua.LState, value lua.LValue, caller string) *DockerMemoryShare {
	options := luavalue.CheckOptions(L, value, caller, spec.DockerMemoryShare.Names()...)
	if !options.Has("minimum") {
		options.Fail("minimum", "is required")
	}
	share := &DockerMemoryShare{MinimumBytes: options.Size("minimum", 0, 16<<20, 64<<30)}
	if options.Has("share") {
		parsed, err := parseShare(options.String("share", ""))
		if err != nil {
			options.Fail("share", "%s", err.Error())
		}
		share.Share = parsed
	}
	return share
}

func readDockerCPUShare(L *lua.LState, value lua.LValue, caller string) *DockerCPUShare {
	options := luavalue.CheckOptions(L, value, caller, spec.DockerCPUShare.Names()...)
	if !options.Has("minimum") {
		options.Fail("minimum", "is required")
	}
	share := &DockerCPUShare{Minimum: options.Number("minimum", 0, 0.1, 64)}
	if options.Has("share") {
		parsed, err := parseShare(options.String("share", ""))
		if err != nil {
			options.Fail("share", "%s", err.Error())
		}
		share.Share = parsed
	}
	return share
}

func parseShare(text string) (float64, error) {
	text = strings.TrimSpace(text)
	if !strings.HasSuffix(text, "%") {
		return 0, fmt.Errorf("must be a percent such as \"50%%\"")
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(text, "%")), 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 || number > 100 {
		return 0, fmt.Errorf("must be in (0, 100]")
	}
	return number / 100, nil
}

func validateDockerAllocation(docker *DockerManifest) error {
	if docker.Limits.Configurable && len(docker.Allocation) == 0 {
		return fmt.Errorf("configurable requires allocation")
	}
	if !docker.Limits.Configurable && len(docker.Allocation) > 0 {
		return fmt.Errorf("allocation requires limits.configurable")
	}
	if !docker.Limits.Configurable {
		return nil
	}
	flattened := FlattenAllocation(docker.Allocation)
	if len(flattened) == 0 {
		return fmt.Errorf("must list every container")
	}
	var memoryShare, cpuShare float64
	for _, item := range flattened {
		memoryShare += item.MemoryShare
		cpuShare += item.CPUShare
	}
	if memoryShare > 1+1e-9 {
		return fmt.Errorf("memory shares sum to more than 100%%")
	}
	if cpuShare > 1+1e-9 {
		return fmt.Errorf("cpu shares sum to more than 100%%")
	}
	cpuMinimum, memoryMinimum, err := dockerhost.AggregateMinima(flattened)
	if err != nil {
		return err
	}
	if docker.Limits.MemoryBytes < memoryMinimum {
		return fmt.Errorf("limits.memory is below the aggregate minimum")
	}
	if docker.Limits.CPU+1e-9 < cpuMinimum {
		return fmt.Errorf("limits.cpu is below the aggregate minimum")
	}
	return nil
}

// FlattenAllocation turns nested compose allocation into container keys.
func FlattenAllocation(allocation map[string]DockerAllocation) map[string]dockerhost.ContainerAllocation {
	flattened := map[string]dockerhost.ContainerAllocation{}
	for key, entry := range allocation {
		if len(entry.Services) > 0 {
			for service, nested := range entry.Services {
				if nested.Memory == nil || nested.CPU == nil {
					continue
				}
				flattened[dockerhost.AllocationKey(key, service)] = dockerhost.ContainerAllocation{
					MemoryMinimumBytes: nested.Memory.MinimumBytes,
					MemoryShare:        nested.Memory.Share,
					CPUMinimum:         nested.CPU.Minimum,
					CPUShare:           nested.CPU.Share,
				}
			}
			continue
		}
		if entry.Memory == nil || entry.CPU == nil {
			continue
		}
		flattened[key] = dockerhost.ContainerAllocation{
			MemoryMinimumBytes: entry.Memory.MinimumBytes,
			MemoryShare:        entry.Memory.Share,
			CPUMinimum:         entry.CPU.Minimum,
			CPUShare:           entry.CPU.Share,
		}
	}
	return flattened
}

// Permissions are what the operator approves: hosts, the Docker table and
// the locked libraries. Digest identifies them.
type Permissions struct {
	Hosts     []string          `json:"hosts"`
	Unsafe    bool              `json:"unsafe"`
	Docker    *DockerManifest   `json:"docker"`
	Libraries map[string]string `json:"libraries"`
	Digest    string            `json:"digest"`
}

// Permissions returns what the manifest asks for. libraries maps each
// library id to the locked version and source shown at approval.
func (manifest *Manifest) Permissions(libraries map[string]string) Permissions {
	permissions := Permissions{
		Hosts:     slices.Sorted(slices.Values(manifest.Hosts)),
		Unsafe:    manifest.Unsafe,
		Docker:    manifest.Docker,
		Libraries: libraries,
	}
	if permissions.Libraries == nil {
		permissions.Libraries = map[string]string{}
	}
	if permissions.Hosts == nil {
		permissions.Hosts = []string{}
	}
	if manifest.Docker != nil {
		docker := *manifest.Docker
		if docker.Images == nil {
			docker.Images = map[string]string{}
		}
		if docker.Builds == nil {
			docker.Builds = map[string]dockerhost.BuildSource{}
		}
		permissions.Docker = &docker
	}
	return permissions.sealed()
}

// sealed sets the digest that identifies the permissions.
func (permissions Permissions) sealed() Permissions {
	permissions.Digest = ""
	encoded, err := json.Marshal(permissions)
	if err != nil {
		panic(fmt.Sprintf("encode plugin permissions: %v", err))
	}
	sum := sha256.Sum256(encoded)
	permissions.Digest = hex.EncodeToString(sum[:])
	return permissions
}

// Widens reports whether next asks for more than previous: a new host, a
// new or larger Docker table, or a new library.
func (permissions Permissions) Widens(previous Permissions) bool {
	if previous.Unsafe != permissions.Unsafe && permissions.Unsafe {
		return true
	}
	for _, host := range permissions.Hosts {
		if !slices.Contains(previous.Hosts, host) {
			return true
		}
	}
	for id := range permissions.Libraries {
		if _, ok := previous.Libraries[id]; !ok {
			return true
		}
	}
	if permissions.Docker == nil {
		return false
	}
	if previous.Docker == nil {
		return true
	}
	for name, reference := range permissions.Docker.Images {
		if previous.Docker.Images[name] != reference {
			return true
		}
	}
	for name, build := range permissions.Docker.Builds {
		if previous.Docker.Builds[name] != build {
			return true
		}
	}
	current, old := permissions.Docker.Limits, previous.Docker.Limits
	if current.MemoryBytes > old.MemoryBytes || current.CPU > old.CPU || current.Pids > old.Pids ||
		current.Containers > old.Containers || current.GPUs > old.GPUs || current.ShmBytes > old.ShmBytes {
		return true
	}
	if current.Configurable && !old.Configurable {
		return true
	}
	if current.Configurable {
		nextCPU, nextMemory, nextErr := dockerhost.AggregateMinima(FlattenAllocation(permissions.Docker.Allocation))
		previousCPU, previousMemory := 0.0, int64(0)
		if old.Configurable {
			var previousErr error
			previousCPU, previousMemory, previousErr = dockerhost.AggregateMinima(FlattenAllocation(previous.Docker.Allocation))
			if previousErr != nil {
				return true
			}
		}
		if nextErr != nil || nextCPU > previousCPU || nextMemory > previousMemory {
			return true
		}
	}
	return false
}

// DockerPolicy returns the Docker policy of a manifest, or false when it
// has no docker table.
func (manifest *Manifest) DockerPolicy(pluginID string) (dockerhost.Policy, bool) {
	if manifest.Docker == nil {
		return dockerhost.Policy{}, false
	}
	policy := dockerhost.Policy{PluginID: pluginID, Directives: manifest.Docker.Directives(), AllowHosts: manifest.Hosts}
	if manifest.Docker.Limits.Configurable {
		policy.Configurable = true
		policy.Allocation = FlattenAllocation(manifest.Docker.Allocation)
		if cpu, memory, err := dockerhost.AggregateMinima(policy.Allocation); err == nil {
			policy.MinimumCPU = cpu
			policy.MinimumMemoryBytes = memory
		}
	}
	return policy, true
}
