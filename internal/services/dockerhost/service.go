package dockerhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

// PolicySource lists the policies of every installed plugin, enabled or
// disabled. A plugin that declares no Docker table has empty directives: it
// still counts as installed, so the sweep keeps objects it created before.
type PolicySource func(ctx context.Context) ([]Policy, error)

// ConnectionRemovedHook runs after the operator removes the Docker host.
type ConnectionRemovedHook func(ctx context.Context) error

// ContainerChangedHook hears that a container of a plugin changed its state.
type ContainerChangedHook func(pluginID string)

// Service owns the Docker host on behalf of plugins.
type Service struct {
	database *gorm.DB

	wiringMu          sync.RWMutex
	logger            *slog.Logger
	policies          PolicySource
	connectionRemoved ConnectionRemovedHook
	containerChanged  ContainerChangedHook
	proxyRouter       ProxyRouter
	routePolicy       RoutePolicyProvider

	uplink *uplinkManager

	// connectionMu serializes connection changes: the leaving check, the
	// host cleanup and the store.
	connectionMu sync.Mutex

	sessionMu sync.Mutex
	current   *session

	// pluginLocks orders target operations against plugin-wide teardown.
	pluginLocks lockTable[sync.RWMutex]
	// targetLocks serializes operations per plugin and target.
	targetLocks lockTable[sync.Mutex]

	imagesMu sync.Mutex
	images   map[string]*imageTask

	transportsMu sync.Mutex
	transports   map[transportKey]*http.Transport

	requestsMu sync.Mutex
	inFlight   map[containerKey]*requestTracker

	wslKeeper wslKeeper
}

// New builds the service on the durable database handle.
func New(database *db.Database) *Service {
	svc := &Service{
		database:   database.Handle,
		images:     map[string]*imageTask{},
		transports: map[transportKey]*http.Transport{},
		inFlight:   map[containerKey]*requestTracker{},
	}
	svc.uplink = newUplinkManager(svc)
	return svc
}

// SetLogger wires structured logging.
func (service *Service) SetLogger(logger *slog.Logger) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.logger = logger
}

// SetPolicySource wires the installed plugin policies for cleanup sweeps.
func (service *Service) SetPolicySource(source PolicySource) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.policies = source
}

// SetConnectionRemovedHook wires the work that follows removing the Docker
// host.
func (service *Service) SetConnectionRemovedHook(hook ConnectionRemovedHook) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.connectionRemoved = hook
}

// SetContainerChangedHook wires the events of plugin containers.
func (service *Service) SetContainerChangedHook(hook ContainerChangedHook) {
	service.wiringMu.Lock()
	defer service.wiringMu.Unlock()
	service.containerChanged = hook
}

func (service *Service) getLogger() *slog.Logger {
	service.wiringMu.RLock()
	defer service.wiringMu.RUnlock()
	return service.logger
}

func (service *Service) logInfo(message string, arguments ...any) {
	if logger := service.getLogger(); logger != nil {
		logger.Info(message, append([]any{"subsystem", "docker"}, arguments...)...)
	}
}

func (service *Service) logWarn(message string, arguments ...any) {
	if logger := service.getLogger(); logger != nil {
		logger.Warn(message, append([]any{"subsystem", "docker"}, arguments...)...)
	}
}

func (service *Service) logDebug(message string, arguments ...any) {
	if logger := service.getLogger(); logger != nil {
		logger.Debug(message, append([]any{"subsystem", "docker"}, arguments...)...)
	}
}

// session is one live daemon connection with the settings it was built
// from.
type session struct {
	// lifetime ends with the session, for calls that stay open.
	lifetime     context.Context
	end          context.CancelFunc
	client       *dockerengine.Client
	endpoint     dockerengine.Endpoint
	namespace    string
	instanceID   string
	dialMode     string
	gatewayImage string
	info         dockerengine.SystemInfo
	version      dockerengine.VersionInfo
}

// sessionProbeTimeout bounds the version and info calls of a new session.
const sessionProbeTimeout = 20 * time.Second

// session returns the live session, connecting on first use. Failures are
// not cached: the next call tries again.
func (service *Service) session(ctx context.Context) (*session, error) {
	service.sessionMu.Lock()
	defer service.sessionMu.Unlock()
	if service.current != nil {
		return service.current, nil
	}
	row, err := service.loadConnectionRow(ctx, service.database)
	if err != nil {
		return nil, newFault(ReasonUnreachable, err, "read docker connection: %v", err)
	}
	if row.Endpoint == "" {
		return nil, newFault(ReasonUnconfigured, nil, "docker is not configured: set the endpoint in Settings")
	}
	options, err := connectorOptions(row)
	if err != nil {
		return nil, newFault(ReasonUnconfigured, err, "docker endpoint: %v", err)
	}
	connector, err := dockerengine.NewConnector(options)
	if err != nil {
		return nil, newFault(ReasonUnconfigured, err, "docker connection: %v", err)
	}
	client := dockerengine.NewClient(connector)
	probe, cancel := context.WithTimeout(ctx, sessionProbeTimeout)
	defer cancel()
	version, err := client.Version(probe)
	if err != nil {
		client.Close()
		return nil, daemonFault(err, "docker daemon at %s: %v", options.Endpoint.String(), err)
	}
	info, err := client.Info(probe)
	if err != nil {
		client.Close()
		return nil, daemonFault(err, "docker daemon info: %v", err)
	}
	if info.OSType != "" && info.OSType != "linux" {
		client.Close()
		return nil, newFault(ReasonUnconfigured, nil, "docker daemon runs %s containers: only linux is supported", info.OSType)
	}
	lifetime, end := context.WithCancel(context.Background())
	current := &session{
		lifetime:     lifetime,
		end:          end,
		client:       client,
		endpoint:     options.Endpoint,
		namespace:    row.Namespace,
		instanceID:   row.InstanceID,
		gatewayImage: row.GatewayImage,
		info:         info,
		version:      version,
	}
	current.dialMode = resolveDialMode(row.DialMode, options.Endpoint, info)
	service.current = current
	service.logInfo("Docker daemon connected", "endpoint", options.Endpoint.String(), "version", version.Version, "dial_mode", current.dialMode)
	return current, nil
}

// daemonFault classifies a failed first call: a connection failure keeps
// its stage, a daemon answer is the daemon stage.
func daemonFault(err error, format string, arguments ...any) *Fault {
	fault := newFault(ReasonUnreachable, err, format, arguments...)
	var apiError *dockerengine.APIError
	if fault.Stage == "" && errors.As(err, &apiError) {
		fault.Stage = StageDaemon
	}
	return fault
}

// resolveDialMode applies the fixed auto table: route where the router or
// the SSH host reaches container addresses, relay elsewhere.
func resolveDialMode(configured string, endpoint dockerengine.Endpoint, info dockerengine.SystemInfo) string {
	if configured == DialModeRoute || configured == DialModeRelay {
		return configured
	}
	if info.Rootless() {
		return DialModeRelay
	}
	switch endpoint.Kind {
	case dockerengine.EndpointSSH:
		return DialModeRoute
	case dockerengine.EndpointUnix:
		if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" {
			return DialModeRoute
		}
	}
	return DialModeRelay
}

// resetSession closes the live session and drops every cache bound to it.
func (service *Service) resetSession() {
	var current *session
	service.uplink.stopAll(func() {
		service.sessionMu.Lock()
		current = service.current
		service.current = nil
		service.sessionMu.Unlock()
	})
	service.dropTransports(func(transportKey) bool { return true })
	if current != nil {
		current.end()
		current.client.Close()
	}
}

// ResumeConnection restores what the stored connection needs before the
// first daemon call: on Windows, the WSL distro of the daemon keeps running.
func (service *Service) ResumeConnection(ctx context.Context) error {
	row, err := service.loadConnectionRow(ctx, service.database)
	if err != nil {
		return err
	}
	service.keepWSLDistribution(row.WSLDistribution)
	return nil
}

// Close releases the daemon connection and lets the WSL distro idle.
func (service *Service) Close() {
	service.resetSession()
	service.keepWSLDistribution("")
}

// faultFromError wraps a daemon error as a fault. Unavailable transports
// become unreachable. The session stays: its connector redials a lost
// connection on the next call, and a reset here would close a session that
// other calls still hold.
func (service *Service) faultFromError(err error, format string, arguments ...any) error {
	if err == nil {
		return nil
	}
	if _, ok := AsFault(err); ok {
		return err
	}
	var specErr *SpecError
	if errors.As(err, &specErr) {
		return err
	}
	message := fmt.Sprintf(format, arguments...) + ": " + err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return newFault(ReasonTimeout, err, "%s", message)
	case errors.Is(err, dockerengine.ErrUnavailable):
		return newFault(ReasonUnreachable, err, "%s", message)
	case errors.Is(err, dockerengine.ErrNotFound):
		return newFault(ReasonNotFound, err, "%s", message)
	default:
		return newFault(ReasonDaemonError, err, "%s", message)
	}
}

// ConnectionTest is the answer of a connection test.
type ConnectionTest struct {
	ServerVersion    string `json:"server_version"`
	APIVersion       string `json:"api_version"`
	OperatingSystem  string `json:"operating_system"`
	Architecture     string `json:"architecture"`
	Rootless         bool   `json:"rootless"`
	GPU              bool   `json:"gpu"`
	TransparentProxy bool   `json:"transparent_proxy"`
	DialMode         string `json:"dial_mode"`
	GatewayImage     string `json:"gateway_image"`
}

// TestConnection reads the daemon over the live session and makes sure the
// gateway image exists. A settings change already replaced the session.
func (service *Service) TestConnection(ctx context.Context) (ConnectionTest, error) {
	current, err := service.session(ctx)
	if err != nil {
		return ConnectionTest{}, err
	}
	image, err := service.ensureGatewayImage(ctx, current)
	if err != nil {
		return ConnectionTest{}, err
	}
	transparent := service.probeNFTables(ctx, current, image)
	return ConnectionTest{
		ServerVersion:    current.version.Version,
		APIVersion:       current.version.APIVersion,
		OperatingSystem:  current.info.OperatingSystem,
		Architecture:     current.info.Architecture,
		Rootless:         current.info.Rootless(),
		GPU:              current.info.GPUCapable(),
		TransparentProxy: transparent,
		DialMode:         current.dialMode,
		GatewayImage:     image,
	}, nil
}

func (service *Service) probeNFTables(ctx context.Context, current *session, image string) bool {
	name := current.namespace + ".probe-nftables"
	_ = current.client.ContainerRemove(ctx, name)
	id, err := current.client.ContainerCreate(ctx, name, dockerengine.ContainerConfig{
		Image: image,
		Cmd:   []string{"probe-nftables"},
		HostConfig: dockerengine.HostConfig{
			Memory:      16 << 20,
			MemorySwap:  16 << 20,
			CapDrop:     []string{"ALL"},
			CapAdd:      []string{"NET_ADMIN"},
			SecurityOpt: []string{"no-new-privileges:true"},
			NetworkMode: "none",
		},
	})
	if err != nil {
		return false
	}
	defer func() { _ = current.client.ContainerRemove(ctx, id) }()
	if err := current.client.ContainerStart(ctx, id); err != nil {
		return false
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		details, err := current.client.ContainerInspect(ctx, id)
		if err != nil {
			return false
		}
		if !details.State.Running {
			return details.State.ExitCode == 0
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
	return false
}

// lock serializes operations on one plugin target. It holds the plugin
// lock shared, so a plugin-wide teardown never overlaps a target operation.
func (service *Service) lock(pluginID, key string) func() {
	plugin := service.pluginLocks.acquire(pluginID)
	plugin.RLock()
	unlockTarget := service.lockTarget(pluginID, key)
	return func() {
		unlockTarget()
		plugin.RUnlock()
		service.pluginLocks.release(pluginID)
	}
}

// lockPlugin holds the plugin lock exclusively for a plugin-wide teardown:
// it waits for running target operations and blocks new ones.
func (service *Service) lockPlugin(pluginID string) func() {
	plugin := service.pluginLocks.acquire(pluginID)
	plugin.Lock()
	return func() {
		plugin.Unlock()
		service.pluginLocks.release(pluginID)
	}
}

// lockTarget holds the mutex of one plugin target. Callers that already
// hold the plugin lock shared take it directly: a second shared hold
// deadlocks behind a waiting teardown.
func (service *Service) lockTarget(pluginID, key string) func() {
	name := pluginID + "\x00" + key
	target := service.targetLocks.acquire(name)
	target.Lock()
	return func() {
		target.Unlock()
		service.targetLocks.release(name)
	}
}

// lockTable hands out one lock per name and forgets it when the last
// holder releases it. A caller takes its reference before it waits on the
// lock and drops it after it unlocks, so an entry with a waiter is never
// deleted and every caller of one name shares one lock.
type lockTable[Lock any] struct {
	mu      sync.Mutex
	entries map[string]*lockEntry[Lock]
}

type lockEntry[Lock any] struct {
	lock       Lock
	references int
}

func (table *lockTable[Lock]) acquire(name string) *Lock {
	table.mu.Lock()
	defer table.mu.Unlock()
	if table.entries == nil {
		table.entries = map[string]*lockEntry[Lock]{}
	}
	entry, ok := table.entries[name]
	if !ok {
		entry = &lockEntry[Lock]{}
		table.entries[name] = entry
	}
	entry.references++
	return &entry.lock
}

// release drops one reference taken by acquire. The caller has unlocked
// the lock first.
func (table *lockTable[Lock]) release(name string) {
	table.mu.Lock()
	defer table.mu.Unlock()
	entry := table.entries[name]
	entry.references--
	if entry.references == 0 {
		delete(table.entries, name)
	}
}
