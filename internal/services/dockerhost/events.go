package dockerhost

import (
	"context"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

// eventRetryInterval is the wait before the watcher looks for a session
// again or reopens a broken event stream.
const eventRetryInterval = 5 * time.Second

// watchContainers passes the state changes of plugin containers to the
// container hook until ctx ends. It follows the live session and never
// opens one: without a session no plugin uses a container.
func (service *Service) watchContainers(ctx context.Context) {
	for ctx.Err() == nil {
		service.sessionMu.Lock()
		current := service.current
		service.sessionMu.Unlock()
		if current != nil {
			if err := service.streamContainerEvents(ctx, current); err != nil && ctx.Err() == nil {
				service.logDebug("Docker event stream ends", "error", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(eventRetryInterval):
		}
	}
}

// streamContainerEvents reads one event stream until it breaks or the
// session closes.
func (service *Service) streamContainerEvents(ctx context.Context, current *session) error {
	streamContext, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(current.lifetime, cancel)
	defer stop()
	return current.client.ContainerEvents(streamContext, current.namespaceLabels(), func(event dockerengine.ContainerEvent) {
		pluginID := event.Actor.Attributes[labelPlugin]
		role := event.Actor.Attributes[labelRole]
		if pluginID == "" || (role != roleContainer && role != roleService) || current.foreign(event.Actor.Attributes) {
			return
		}
		service.wiringMu.RLock()
		hook := service.containerChanged
		service.wiringMu.RUnlock()
		if hook != nil {
			hook(pluginID)
		}
	})
}
