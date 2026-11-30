package dockerhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
)

// Background and shutdown bounds.
const (
	sweepInterval          = time.Hour
	gatewayEventInterval   = 30 * time.Second
	shutdownStopTimeout    = 10
	shutdownWorkers        = 4
	backgroundCallTimeout  = 2 * time.Minute
	containerActionTimeout = 10
)

// StopPlugin stops every container of a plugin, its gateway included,
// under the exclusive plugin lock. Missing Docker settings stop nothing.
func (service *Service) StopPlugin(ctx context.Context, pluginID string) error {
	current, err := service.session(ctx)
	if err != nil {
		if fault, ok := AsFault(err); ok && fault.Reason == ReasonUnconfigured {
			return nil
		}
		return err
	}
	unlock := service.lockPlugin(pluginID)
	defer unlock()
	listed, err := current.client.ContainerList(ctx, map[string]string{labelNamespace: current.namespace, labelPlugin: pluginID})
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	return service.stopContainers(ctx, current, listed)
}

// stopContainers stops running containers with a bounded worker pool.
func (service *Service) stopContainers(ctx context.Context, current *session, containers []dockerengine.ContainerSummary) error {
	work := make(chan dockerengine.ContainerSummary)
	var group sync.WaitGroup
	var failureMu sync.Mutex
	var failure error
	for worker := 0; worker < shutdownWorkers; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for summary := range work {
				if err := current.client.ContainerStop(ctx, summary.ID, shutdownStopTimeout); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
					failureMu.Lock()
					failure = errors.Join(failure, service.faultFromError(err, "stop %s", strings.TrimPrefix(firstName(summary), "/")))
					failureMu.Unlock()
				}
			}
		}()
	}
	for _, summary := range containers {
		if summary.State == "running" || summary.State == "restarting" || summary.State == "paused" {
			work <- summary
		}
	}
	close(work)
	group.Wait()
	return failure
}

func firstName(summary dockerengine.ContainerSummary) string {
	if len(summary.Names) > 0 {
		return summary.Names[0]
	}
	return summary.ID
}

// StopAll stops every running container of this router. The shutdown path
// calls it after plugin deinitialize hooks.
func (service *Service) StopAll(ctx context.Context) error {
	current, err := service.session(ctx)
	if err != nil {
		if fault, ok := AsFault(err); ok && fault.Reason == ReasonUnconfigured {
			return nil
		}
		return err
	}
	listed, err := current.client.ContainerList(ctx, current.namespaceLabels())
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	err = service.stopContainers(ctx, current, listed)
	if err == nil {
		service.logInfo("Docker containers stopped", "count", len(listed))
	}
	return err
}

// RemovePlugin removes every object of a plugin: containers, gateway,
// networks, volumes and built images.
func (service *Service) RemovePlugin(ctx context.Context, pluginID string) error {
	current, err := service.session(ctx)
	if err != nil {
		if fault, ok := AsFault(err); ok && fault.Reason == ReasonUnconfigured {
			return nil
		}
		return err
	}
	unlock := service.lockPlugin(pluginID)
	defer unlock()
	err = service.removeOwned(ctx, current, pluginID)
	if err == nil {
		service.logInfo("Docker objects of plugin removed", "plugin_id", pluginID)
	}
	return err
}

// removeOwned removes the namespace objects of one plugin. The caller holds
// the plugin lock exclusively.
func (service *Service) removeOwned(ctx context.Context, current *session, pluginID string) error {
	labels := current.namespaceLabels()
	labels[labelPlugin] = pluginID
	err := service.removeLabeled(ctx, current, labels)
	service.dropTransports(func(key transportKey) bool { return key.pluginID == pluginID })
	return err
}

// clearNamespace removes every object of the stored namespace on the stored
// host: containers, gateways, networks, volumes and built images. It holds
// the lock of every plugin that owns objects or is installed and returns
// the release. The caller releases after it drops the session, so no target
// operation creates objects on the old host in between.
func (service *Service) clearNamespace(ctx context.Context) (func(), error) {
	current, err := service.session(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostCleanup, err)
	}
	pluginIDs, err := service.owners(ctx, current)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostCleanup, err)
	}
	service.wiringMu.RLock()
	source := service.policies
	service.wiringMu.RUnlock()
	if source != nil {
		installed, err := installedPlugins(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrHostCleanup, err)
		}
		pluginIDs = append(pluginIDs, sortedKeys(installed)...)
	}
	slices.Sort(pluginIDs)
	pluginIDs = slices.Compact(pluginIDs)
	unlocks := make([]func(), 0, len(pluginIDs))
	for _, pluginID := range pluginIDs {
		unlocks = append(unlocks, service.lockPlugin(pluginID))
	}
	release := func() {
		for index := len(unlocks) - 1; index >= 0; index-- {
			unlocks[index]()
		}
	}
	if err := service.removeLabeled(ctx, current, current.namespaceLabels()); err != nil {
		release()
		return nil, fmt.Errorf("%w: %w", ErrHostCleanup, err)
	}
	service.logInfo("Docker objects of namespace removed", "namespace", current.namespace, "endpoint", current.endpoint.String())
	return release, nil
}

// removeLabeled removes the objects that carry all labels: containers
// first, then networks, volumes and images.
func (service *Service) removeLabeled(ctx context.Context, current *session, labels map[string]string) error {
	var failures error
	containers, err := current.client.ContainerList(ctx, labels)
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	for _, summary := range containers {
		if err := current.client.ContainerRemove(ctx, summary.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove container %s", firstName(summary)))
		}
	}
	networks, err := current.client.NetworkList(ctx, labels)
	if err != nil {
		return errors.Join(failures, service.faultFromError(err, "list networks"))
	}
	for _, network := range networks {
		if err := current.client.NetworkRemove(ctx, network.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove network %s", network.Name))
		}
	}
	volumes, err := current.client.VolumeList(ctx, labels)
	if err != nil {
		return errors.Join(failures, service.faultFromError(err, "list volumes"))
	}
	for _, volume := range volumes {
		if err := current.client.VolumeRemove(ctx, volume.Name); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove volume %s", volume.Name))
		}
	}
	images, err := current.client.ImageList(ctx, labels)
	if err != nil {
		return errors.Join(failures, service.faultFromError(err, "list images"))
	}
	for _, image := range images {
		if err := current.client.ImageRemove(ctx, image.ID); err != nil {
			failures = errors.Join(failures, service.faultFromError(err, "remove image %s", image.ID))
		}
	}
	return failures
}

// retireOutdated removes the workload containers of a plugin that run an
// outdated image: a reference the policy no longer declares, or an image ID
// other than the one the reference resolves to now. A declared reference
// with no image keeps its containers. Volumes stay, and the next ensure
// creates the container again. It holds the plugin lock exclusively.
func (service *Service) retireOutdated(ctx context.Context, current *session, policy Policy) error {
	declared := map[string]string{}
	for _, request := range current.declaredImages(policy) {
		summary, err := current.client.ImageInspect(ctx, request.reference)
		if err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			return service.faultFromError(err, "inspect image %s", request.reference)
		}
		declared[request.reference] = summary.ID
	}
	unlock := service.lockPlugin(policy.PluginID)
	defer unlock()
	containers, err := service.pluginContainers(ctx, current, policy.PluginID, "")
	if err != nil {
		return err
	}
	var failures error
	for _, summary := range containers {
		details, err := current.client.ContainerInspect(ctx, summary.ID)
		if errors.Is(err, dockerengine.ErrNotFound) {
			continue
		}
		if err != nil {
			failures = errors.Join(failures, service.faultFromError(err, "inspect container %s", firstName(summary)))
			continue
		}
		imageID, listed := declared[details.Config.Image]
		if listed && (imageID == "" || imageID == details.Image) {
			continue
		}
		if err := current.client.ContainerRemove(ctx, details.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove container %s", firstName(summary)))
			continue
		}
		place := target{key: details.Config.Labels[labelKey], service: details.Config.Labels[labelService]}
		service.dropTransports(func(key transportKey) bool {
			return key.pluginID == policy.PluginID && key.target == place.String()
		})
		service.logInfo("Docker container outdated", "plugin_id", policy.PluginID, "container_key", place.String(), "image", details.Config.Image)
	}
	return failures
}

// Sweep removes namespace objects whose plugin is no longer installed with
// @require_api docker. It checks each owner again under the exclusive
// plugin lock, so a plugin installed during the sweep keeps its objects.
func (service *Service) Sweep(ctx context.Context) error {
	service.wiringMu.RLock()
	source := service.policies
	service.wiringMu.RUnlock()
	if source == nil {
		return nil
	}
	current, err := service.session(ctx)
	if err != nil {
		if fault, ok := AsFault(err); ok && fault.Reason == ReasonUnconfigured {
			return nil
		}
		return err
	}
	owners, err := service.owners(ctx, current)
	if err != nil {
		return err
	}
	installed, err := installedPlugins(ctx, source)
	if err != nil {
		return err
	}
	var failures error
	for _, pluginID := range owners {
		if !installed[pluginID] {
			failures = errors.Join(failures, service.sweepOwner(ctx, current, source, pluginID))
		}
	}
	return failures
}

// sweepOwner removes the objects of one plugin unless it is installed by
// the time the exclusive plugin lock is held.
func (service *Service) sweepOwner(ctx context.Context, current *session, source PolicySource, pluginID string) error {
	unlock := service.lockPlugin(pluginID)
	defer unlock()
	installed, err := installedPlugins(ctx, source)
	if err != nil || installed[pluginID] {
		return err
	}
	return service.removeOwned(ctx, current, pluginID)
}

// StopInactive stops the running containers of installed plugins that are
// not active: disabled, or without an enabled provider. The daemon starts
// an on-failure container again after its own restart (a WSL distro boot),
// so the router checks on every gateway poll. It uses a live session only.
func (service *Service) StopInactive(ctx context.Context) error {
	service.wiringMu.RLock()
	source := service.policies
	service.wiringMu.RUnlock()
	service.sessionMu.Lock()
	current := service.current
	service.sessionMu.Unlock()
	if source == nil || current == nil {
		return nil
	}
	policies, err := source(ctx)
	if err != nil {
		return err
	}
	inactive := map[string]bool{}
	for _, policy := range policies {
		if !policy.Active {
			inactive[policy.PluginID] = true
		}
	}
	if len(inactive) == 0 {
		return nil
	}
	listed, err := current.client.ContainerList(ctx, current.namespaceLabels())
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	running := map[string]bool{}
	for _, summary := range listed {
		if inactive[summary.Labels[labelPlugin]] && summary.State == "running" {
			running[summary.Labels[labelPlugin]] = true
		}
	}
	var failures error
	for _, pluginID := range sortedKeys(running) {
		if err := service.stopInactivePlugin(ctx, current, source, pluginID); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

// stopInactivePlugin stops the containers of one plugin unless it became
// active by the time the exclusive plugin lock is held.
func (service *Service) stopInactivePlugin(ctx context.Context, current *session, source PolicySource, pluginID string) error {
	unlock := service.lockPlugin(pluginID)
	defer unlock()
	policies, err := source(ctx)
	if err != nil {
		return err
	}
	for _, policy := range policies {
		if policy.PluginID == pluginID && policy.Active {
			return nil
		}
	}
	listed, err := current.client.ContainerList(ctx, map[string]string{labelNamespace: current.namespace, labelPlugin: pluginID})
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	if err := service.stopContainers(ctx, current, listed); err != nil {
		return err
	}
	service.logInfo("Docker containers of an inactive plugin stopped", "plugin_id", pluginID)
	return nil
}

// installedPlugins reads the IDs of the installed Docker plugins.
func installedPlugins(ctx context.Context, source PolicySource) (map[string]bool, error) {
	policies, err := source(ctx)
	if err != nil {
		return nil, err
	}
	installed := map[string]bool{}
	for _, policy := range policies {
		installed[policy.PluginID] = true
	}
	return installed, nil
}

// owners lists the plugin IDs that own namespace objects, sorted.
func (service *Service) owners(ctx context.Context, current *session) ([]string, error) {
	found := map[string]bool{}
	containers, err := current.client.ContainerList(ctx, current.namespaceLabels())
	if err != nil {
		return nil, service.faultFromError(err, "list containers")
	}
	for _, summary := range containers {
		found[summary.Labels[labelPlugin]] = true
	}
	networks, err := current.client.NetworkList(ctx, current.namespaceLabels())
	if err != nil {
		return nil, service.faultFromError(err, "list networks")
	}
	for _, network := range networks {
		found[network.Labels[labelPlugin]] = true
	}
	volumes, err := current.client.VolumeList(ctx, current.namespaceLabels())
	if err != nil {
		return nil, service.faultFromError(err, "list volumes")
	}
	for _, volume := range volumes {
		found[volume.Labels[labelPlugin]] = true
	}
	images, err := current.client.ImageList(ctx, current.namespaceLabels())
	if err != nil {
		return nil, service.faultFromError(err, "list images")
	}
	for _, image := range images {
		found[image.Labels[labelPlugin]] = true
	}
	delete(found, "")
	return sortedKeys(found), nil
}

// RunBackground runs the background work until ctx ends: the startup and
// hourly orphan sweep, and every 30 s the gateway event poll and the stop
// of inactive plugins' containers.
func (service *Service) RunBackground(ctx context.Context) {
	go func() {
		sweep := time.NewTimer(0)
		defer sweep.Stop()
		events := time.NewTicker(gatewayEventInterval)
		defer events.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-sweep.C:
				callContext, cancel := context.WithTimeout(ctx, backgroundCallTimeout)
				if err := service.Sweep(callContext); err != nil {
					service.logWarn("Docker sweep failed", "error", err)
				}
				cancel()
				sweep.Reset(sweepInterval)
			case <-events.C:
				callContext, cancel := context.WithTimeout(ctx, backgroundCallTimeout)
				service.pollGatewayEvents(callContext)
				if err := service.StopInactive(callContext); err != nil {
					service.logWarn("Docker containers of inactive plugins not stopped", "error", err)
				}
				cancel()
			}
		}
	}()
}

// pollGatewayEvents reads new gateway log lines of a live session and logs
// every blocked egress host. It never connects on its own.
func (service *Service) pollGatewayEvents(ctx context.Context) {
	service.sessionMu.Lock()
	current := service.current
	service.sessionMu.Unlock()
	if current == nil {
		return
	}
	labels := current.namespaceLabels()
	labels[labelRole] = roleGateway
	gateways, err := current.client.ContainerList(ctx, labels)
	if err != nil {
		service.logDebug("Docker gateway poll failed", "error", err)
		return
	}
	now := time.Now().Unix()
	for _, summary := range gateways {
		if summary.State != "running" {
			continue
		}
		service.gatewayLogMu.Lock()
		since, seen := service.gatewayLogSince[summary.ID]
		service.gatewayLogMu.Unlock()
		if !seen {
			since = now - int64(gatewayEventInterval.Seconds())
		}
		stdout, _, err := current.client.ContainerLogs(ctx, summary.ID, 0, since, false, maximumLogBytes)
		if err != nil && !errors.Is(err, dockerengine.ErrOutputLimit) {
			service.logDebug("Docker gateway log read failed", "plugin_id", summary.Labels[labelPlugin], "error", err)
			continue
		}
		service.gatewayLogMu.Lock()
		service.gatewayLogSince[summary.ID] = now
		service.gatewayLogMu.Unlock()
		scanner := bufio.NewScanner(strings.NewReader(stdout))
		for scanner.Scan() {
			var event dockergateway.Event
			if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Event != dockergateway.EventEgressBlocked {
				continue
			}
			service.logWarn("Docker egress blocked", "plugin_id", summary.Labels[labelPlugin], "code", "docker_egress_blocked", "host", event.Host, "reason", event.Reason)
		}
	}
}

// PluginView is the dashboard view of one Docker plugin.
type PluginView struct {
	Policy     Policy             `json:"policy"`
	Images     []ImageStatus      `json:"images"`
	Containers []Status           `json:"containers"`
	Error      string             `json:"error,omitempty"`
	ErrorStage string             `json:"error_stage,omitempty"`
	Connection ConnectionSettings `json:"connection"`
}

// View reads the connection and, when Docker is reachable, the images and
// containers of one plugin. A connection failure is part of the view, not
// an error.
func (service *Service) View(ctx context.Context, policy Policy) (PluginView, error) {
	connection, err := service.Connection(ctx)
	if err != nil {
		return PluginView{}, err
	}
	view := PluginView{Policy: policy, Images: []ImageStatus{}, Containers: []Status{}, Connection: connection}
	current, err := service.session(ctx)
	if err != nil {
		view.setError(err)
		return view, nil
	}
	images, err := service.imageStatuses(ctx, current, policy)
	if err != nil {
		view.setError(err)
		return view, nil
	}
	view.Images = images
	statuses, err := service.listStatuses(ctx, current, policy.PluginID)
	if err != nil {
		view.setError(err)
		return view, nil
	}
	view.Containers = statuses
	return view, nil
}

func (view *PluginView) setError(err error) {
	view.Error = err.Error()
	if fault, ok := AsFault(err); ok {
		view.ErrorStage = fault.Stage
	}
}

// Container actions the dashboard offers.
const (
	ActionStart  = "start"
	ActionStop   = "stop"
	ActionRemove = "remove"
)

// OperatorAction runs one dashboard action.
func (service *Service) OperatorAction(ctx context.Context, policy Policy, text, action string) error {
	switch action {
	case ActionStart:
		_, err := service.Start(ctx, policy, text)
		return err
	case ActionStop, ActionRemove:
	default:
		return specError("unknown action %q", action)
	}
	current, err := service.session(ctx)
	if err != nil {
		return err
	}
	if action == ActionStop {
		_, err = service.stopTarget(ctx, current, policy, text, containerActionTimeout)
		return err
	}
	return service.removeTarget(ctx, current, policy, text, false)
}
