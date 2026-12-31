package dockerhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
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
	service.uplink.stopPlugin(pluginID)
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
		if current.foreign(summary.Labels) {
			continue
		}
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
	service.uplink.stopAll(nil)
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
	service.uplink.stopPlugin(pluginID)
	err = service.removeOwned(ctx, current, pluginID)
	if err == nil {
		service.logInfo("Docker objects of plugin removed", "plugin_id", pluginID)
	}
	return err
}

// removeOwned removes the objects of one uninstalled plugin, volumes
// included. The caller holds the plugin lock exclusively.
func (service *Service) removeOwned(ctx context.Context, current *session, pluginID string) error {
	labels := current.namespaceLabels()
	labels[labelPlugin] = pluginID
	err := service.removeLabeled(ctx, current, labels, removeVolumes)
	service.dropTransports(func(key transportKey) bool { return key.pluginID == pluginID })
	return err
}

// Whether a removal takes volumes. Volumes hold user data such as sign-ins:
// only an explicit uninstall or host cleanup removes them.
const (
	keepVolumes   = false
	removeVolumes = true
)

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
	pluginIDs, err := service.owners(ctx, current, current.namespaceLabels())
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
	if err := service.removeLabeled(ctx, current, current.namespaceLabels(), removeVolumes); err != nil {
		release()
		return nil, fmt.Errorf("%w: %w", ErrHostCleanup, err)
	}
	service.logInfo("Docker objects of namespace removed", "namespace", current.namespace, "endpoint", current.endpoint.String())
	return release, nil
}

// removeLabeled removes the objects that carry all labels: containers
// first, then networks, volumes when volumes is set, and images. Objects
// another router created are never removed. Every removal logs.
func (service *Service) removeLabeled(ctx context.Context, current *session, labels map[string]string, volumes bool) error {
	var failures error
	removed := func(kind, name string, labels map[string]string) {
		service.logInfo("Docker object removed", "object_kind", kind, "object_name", name, "plugin_id", labels[labelPlugin])
	}
	containers, err := current.client.ContainerList(ctx, labels)
	if err != nil {
		return service.faultFromError(err, "list containers")
	}
	for _, summary := range containers {
		if current.foreign(summary.Labels) {
			continue
		}
		if err := current.client.ContainerRemove(ctx, summary.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove container %s", firstName(summary)))
			continue
		}
		removed("container", strings.TrimPrefix(firstName(summary), "/"), summary.Labels)
	}
	networks, err := current.client.NetworkList(ctx, labels)
	if err != nil {
		return errors.Join(failures, service.faultFromError(err, "list networks"))
	}
	for _, network := range networks {
		if current.foreign(network.Labels) {
			continue
		}
		if err := current.client.NetworkRemove(ctx, network.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
			failures = errors.Join(failures, service.faultFromError(err, "remove network %s", network.Name))
			continue
		}
		removed("network", network.Name, network.Labels)
	}
	if volumes {
		listed, err := current.client.VolumeList(ctx, labels)
		if err != nil {
			return errors.Join(failures, service.faultFromError(err, "list volumes"))
		}
		for _, volume := range listed {
			if current.foreign(volume.Labels) {
				continue
			}
			if err := current.client.VolumeRemove(ctx, volume.Name); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
				failures = errors.Join(failures, service.faultFromError(err, "remove volume %s", volume.Name))
				continue
			}
			removed("volume", volume.Name, volume.Labels)
		}
	}
	images, err := current.client.ImageList(ctx, labels)
	if err != nil {
		return errors.Join(failures, service.faultFromError(err, "list images"))
	}
	for _, image := range images {
		if current.foreign(image.Labels) {
			continue
		}
		if err := current.client.ImageRemove(ctx, image.ID); err != nil {
			failures = errors.Join(failures, service.faultFromError(err, "remove image %s", image.ID))
			continue
		}
		removed("image", image.ID, image.Labels)
	}
	return failures
}

var retireDrainTimeout = 2 * time.Minute

type outdatedContainer struct {
	id    string
	place target
	image string
}

// waitContainerIdle waits until in-flight HTTP calls to key finish, the
// context ends, or deadline passes. It returns true when idle.
func (service *Service) waitContainerIdle(ctx context.Context, key containerKey, deadline time.Time) (bool, error) {
	idle, ok := service.inFlightIdle(key)
	if ok {
		return true, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false, nil
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-idle:
		return true, nil
	case <-timer.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// retireOutdated removes the workload containers of a plugin that run an
// outdated image: a reference the policy no longer declares, or an image ID
// other than the one the reference resolves to now. A declared reference
// with no image keeps its containers. Volumes stay, and the next ensure
// creates the container again. It waits outside the plugin lock for
// in-flight HTTP calls to finish before removing each container.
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
	containers, err := service.pluginContainers(ctx, current, policy.PluginID, "")
	if err != nil {
		unlock()
		return err
	}
	var failures error
	outdated := []outdatedContainer{}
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
		place := target{key: details.Config.Labels[labelKey], service: details.Config.Labels[labelService]}
		outdated = append(outdated, outdatedContainer{id: details.ID, place: place, image: details.Config.Image})
	}
	unlock()

	for _, item := range outdated {
		key := containerKey{pluginID: policy.PluginID, target: item.place.String()}
		deadline := time.Now().Add(retireDrainTimeout)
		for {
			idle, err := service.waitContainerIdle(ctx, key, deadline)
			if err != nil {
				return errors.Join(failures, err)
			}
			unlock := service.lockPlugin(policy.PluginID)
			_, stillIdle := service.inFlightIdle(key)
			if !stillIdle && idle && time.Now().Before(deadline) {
				unlock()
				continue
			}
			details, err := current.client.ContainerInspect(ctx, item.id)
			if errors.Is(err, dockerengine.ErrNotFound) {
				unlock()
				break
			}
			if err != nil {
				unlock()
				failures = errors.Join(failures, service.faultFromError(err, "inspect container %s", item.place.String()))
				break
			}
			// Re-check under the lock in case Ensure replaced the container while draining.
			imageID, listed := declared[details.Config.Image]
			if listed && (imageID == "" || imageID == details.Image) {
				unlock()
				break
			}
			if err := current.client.ContainerRemove(ctx, details.ID); err != nil && !errors.Is(err, dockerengine.ErrNotFound) {
				unlock()
				failures = errors.Join(failures, service.faultFromError(err, "remove container %s", item.place.String()))
				break
			}
			service.dropTransports(func(transport transportKey) bool {
				return transport.pluginID == policy.PluginID && transport.target == item.place.String()
			})
			unlock()
			service.logInfo("Docker container outdated", "plugin_id", policy.PluginID, "container_key", item.place.String(), "image", details.Config.Image)
			break
		}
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
	// Only objects this router labeled: a router that shares the host may
	// share the namespace, and objects from before instance labels could be
	// either router's.
	owners, err := service.owners(ctx, current, current.instanceLabels())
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
// the time the exclusive plugin lock is held. Volumes stay: they hold user
// data, and only an uninstall through the router removes them.
func (service *Service) sweepOwner(ctx context.Context, current *session, source PolicySource, pluginID string) error {
	unlock := service.lockPlugin(pluginID)
	defer unlock()
	installed, err := installedPlugins(ctx, source)
	if err != nil || installed[pluginID] {
		return err
	}
	labels := current.instanceLabels()
	labels[labelPlugin] = pluginID
	err = service.removeLabeled(ctx, current, labels, keepVolumes)
	service.dropTransports(func(key transportKey) bool { return key.pluginID == pluginID })
	return err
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
		if inactive[summary.Labels[labelPlugin]] && summary.State == "running" && !current.foreign(summary.Labels) {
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

// owners lists the plugin IDs that own objects with labels, sorted.
func (service *Service) owners(ctx context.Context, current *session, labels map[string]string) ([]string, error) {
	found := map[string]bool{}
	containers, err := current.client.ContainerList(ctx, labels)
	if err != nil {
		return nil, service.faultFromError(err, "list containers")
	}
	for _, summary := range containers {
		found[summary.Labels[labelPlugin]] = true
	}
	networks, err := current.client.NetworkList(ctx, labels)
	if err != nil {
		return nil, service.faultFromError(err, "list networks")
	}
	for _, network := range networks {
		found[network.Labels[labelPlugin]] = true
	}
	volumes, err := current.client.VolumeList(ctx, labels)
	if err != nil {
		return nil, service.faultFromError(err, "list volumes")
	}
	for _, volume := range volumes {
		found[volume.Labels[labelPlugin]] = true
	}
	images, err := current.client.ImageList(ctx, labels)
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
// hourly orphan sweep, every 30 s the stop of inactive plugins' containers,
// and the watch of container events.
func (service *Service) RunBackground(ctx context.Context) {
	go service.watchContainers(ctx)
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
					service.logWarn("Docker sweep fails", "error", err)
				}
				cancel()
				sweep.Reset(sweepInterval)
			case <-events.C:
				callContext, cancel := context.WithTimeout(ctx, backgroundCallTimeout)
				if err := service.StopInactive(callContext); err != nil {
					service.logWarn("Docker containers of inactive plugins not stopped", "error", err)
				}
				cancel()
			}
		}
	}()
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
