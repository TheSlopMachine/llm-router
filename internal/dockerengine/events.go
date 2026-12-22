package dockerengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// containerStateEvents are the daemon events that change what a container
// status shows. The filter leaves out exec, attach and copy events.
var containerStateEvents = []string{"create", "start", "restart", "pause", "unpause", "die", "oom", "stop", "destroy", "health_status"}

// ContainerEvent is one state change of a container.
type ContainerEvent struct {
	Action string `json:"Action"`
	Actor  struct {
		ID string `json:"ID"`
		// Attributes hold the labels of the container and its name.
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
}

// ContainerEvents reads the state changes of the containers that carry all
// the given labels and passes each one to handle, until ctx ends or the
// stream breaks. It returns the reason, nil when the daemon ends the stream.
func (client *Client) ContainerEvents(ctx context.Context, labels map[string]string, handle func(event ContainerEvent)) error {
	filters, err := json.Marshal(map[string][]string{
		"type": {"container"}, "event": containerStateEvents, "label": labelPairs(labels),
	})
	if err != nil {
		return fmt.Errorf("encode event filter: %w", err)
	}
	response, err := client.do(ctx, request{method: http.MethodGet, path: "/events", query: url.Values{"filters": {string(filters)}}})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	decoder := json.NewDecoder(response.Body)
	for {
		var event ContainerEvent
		if err := decoder.Decode(&event); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read container events: %w", err)
		}
		handle(event)
	}
}
