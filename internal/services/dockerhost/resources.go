package dockerhost

import (
	"context"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

func resourcesChanged(details dockerengine.ContainerDetails, host dockerengine.HostConfig) bool {
	return details.HostConfig.Memory != host.Memory || details.HostConfig.NanoCPUs != host.NanoCPUs
}

func (service *Service) updateResources(ctx context.Context, current *session, place target, id string, host dockerengine.HostConfig) error {
	err := current.client.ContainerUpdate(ctx, id, dockerengine.ContainerResources{
		Memory:     host.Memory,
		MemorySwap: host.Memory,
		NanoCPUs:   host.NanoCPUs,
	})
	if err != nil {
		return service.faultFromError(err, "update resources of %s", place)
	}
	service.logInfo("Docker container resources updated", "container_key", place.String())
	return nil
}

// HostCapacity reads NCPU and MemTotal from the live daemon. Zero values
// mean the capacity is unknown.
func (service *Service) HostCapacity(ctx context.Context) (float64, int64, error) {
	current, err := service.session(ctx)
	if err != nil {
		return 0, 0, err
	}
	return float64(current.info.CPUCount), current.info.MemoryTotal, nil
}

// GPUCapable reports whether the live daemon has an NVIDIA runtime.
func (service *Service) GPUCapable(ctx context.Context) (bool, error) {
	current, err := service.session(ctx)
	if err != nil {
		return false, err
	}
	return current.info.GPUCapable(), nil
}

// ApplyResources writes the allocated memory and CPU of every existing
// workload container. Missing containers stay missing. An update failure
// keeps the previous limits and does not recreate the container.
func (service *Service) ApplyResources(ctx context.Context, policy Policy) error {
	if !policy.Configurable {
		return nil
	}
	current, err := service.session(ctx)
	if err != nil {
		if fault, ok := AsFault(err); ok && fault.Reason == ReasonUnconfigured {
			return nil
		}
		return err
	}
	unlock := service.lockPlugin(policy.PluginID)
	defer unlock()
	containers, err := service.pluginContainers(ctx, current, policy.PluginID, "")
	if err != nil {
		return err
	}
	for _, summary := range containers {
		if current.foreign(summary.Labels) {
			continue
		}
		place := target{key: summary.Labels[labelKey], service: summary.Labels[labelService]}
		allocated, ok := policy.Allocated[place.String()]
		if !ok {
			return specError("container %s is not in docker.allocation", place)
		}
		host := dockerengine.HostConfig{
			Memory:   allocated.MemoryBytes,
			NanoCPUs: allocated.CPUMillicores * 1_000_000,
		}
		details, err := current.client.ContainerInspect(ctx, summary.ID)
		if err != nil {
			return service.faultFromError(err, "inspect container %s", place)
		}
		if !resourcesChanged(details, host) {
			continue
		}
		if err := service.updateResources(ctx, current, place, details.ID, host); err != nil {
			return err
		}
	}
	return nil
}
