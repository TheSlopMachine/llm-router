package dockerhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

// fakeNetwork and fakeContainer model the daemon state the gateway tests
// need. Like the real daemon, removing a network succeeds while only
// stopped containers are attached, and the stopped containers keep the
// endpoint of the removed network.
type fakeNetwork struct {
	id       string
	name     string
	internal bool
	labels   map[string]string
}

type fakeContainer struct {
	id         string
	name       string
	labels     map[string]string
	running    bool
	endpoints  map[string]string // network ID to network name
	reference  string
	imageID    string
	memory     int64
	memorySwap int64
	nanoCPUs   int64
}

// images maps a reference to its image ID. A reference missing from it
// resolves to fakeImageID. volumes and builtImages map a volume name and a
// built image ID to their labels.
type fakeDaemon struct {
	mu          sync.Mutex
	counter     int
	networks    map[string]*fakeNetwork
	containers  map[string]*fakeContainer
	images      map[string]string
	volumes     map[string]map[string]string
	builtImages map[string]map[string]string
	cpuCount    int
	memoryTotal int64
	updateError error
	// events are what GET /events streams.
	logs   func(r *http.Request) []byte
	events chan dockerengine.ContainerEvent
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{
		events:      make(chan dockerengine.ContainerEvent),
		networks:    map[string]*fakeNetwork{},
		containers:  map[string]*fakeContainer{},
		images:      map[string]string{},
		volumes:     map[string]map[string]string{},
		builtImages: map[string]map[string]string{},
		cpuCount:    8,
		memoryTotal: 16 << 30,
	}
}

// serveFakeDaemon serves a fake daemon over loopback TCP.
func serveFakeDaemon(t *testing.T) (*fakeDaemon, dockerengine.Endpoint) {
	t.Helper()
	daemon := newFakeDaemon()
	server := httptest.NewServer(daemon)
	t.Cleanup(server.Close)
	endpoint, err := dockerengine.ParseEndpoint("tcp://" + strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return daemon, endpoint
}

const fakeImageID = "image-1"

func (daemon *fakeDaemon) imageID(reference string) string {
	if id, ok := daemon.images[reference]; ok {
		return id
	}
	return fakeImageID
}

// newFakeSession serves a fake daemon over loopback TCP and returns a
// service holding a session on it.
func newFakeSession(t *testing.T) (*Service, *session, *fakeDaemon) {
	t.Helper()
	daemon, endpoint := serveFakeDaemon(t)
	connector, err := dockerengine.NewConnector(dockerengine.Options{Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	client := dockerengine.NewClient(connector)
	t.Cleanup(func() { _ = client.Close() })
	lifetime, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	current := &session{lifetime: lifetime, end: end, client: client, endpoint: endpoint, namespace: "test", gatewayImage: "gateway:test", dialMode: DialModeRelay, info: dockerengine.SystemInfo{OSType: "linux", CPUCount: 8, MemoryTotal: 16 << 30}}
	service := &Service{images: map[string]*imageTask{}, transports: map[transportKey]*http.Transport{}}
	service.uplink = newUplinkManager(service)
	t.Cleanup(func() { service.uplink.stopAll(nil) })
	service.current = current
	return service, current, daemon
}

func (daemon *fakeDaemon) nextID(prefix string) string {
	daemon.counter++
	return fmt.Sprintf("%s-%d", prefix, daemon.counter)
}

func (daemon *fakeDaemon) network(reference string) *fakeNetwork {
	for _, network := range daemon.networks {
		if network.id == reference || network.name == reference {
			return network
		}
	}
	return nil
}

func (daemon *fakeDaemon) container(reference string) *fakeContainer {
	for _, container := range daemon.containers {
		if container.id == reference || container.name == reference {
			return container
		}
	}
	return nil
}

func matchesLabels(labels map[string]string, filters string) bool {
	var parsed struct {
		Label []string `json:"label"`
	}
	if filters == "" || json.Unmarshal([]byte(filters), &parsed) != nil {
		return true
	}
	for _, pair := range parsed.Label {
		name, value, _ := strings.Cut(pair, "=")
		if labels[name] != value {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeDaemonError(w http.ResponseWriter, status int, format string, arguments ...any) {
	writeJSON(w, status, map[string]string{"message": fmt.Sprintf(format, arguments...)})
}

func (daemon *fakeDaemon) inspectBody(container *fakeContainer) map[string]any {
	networks := map[string]any{}
	for networkID := range container.endpoints {
		networks[networkID] = map[string]string{"NetworkID": networkID}
	}
	return map[string]any{
		"Id":              container.id,
		"Name":            "/" + container.name,
		"Image":           container.imageID,
		"State":           map[string]any{"Running": container.running},
		"Config":          map[string]any{"Image": container.reference, "Labels": container.labels},
		"HostConfig":      map[string]any{"Memory": container.memory, "NanoCpus": container.nanoCPUs},
		"NetworkSettings": map[string]any{"Networks": networks},
	}
}

// serveEvents streams the events that match the label filter until the
// client leaves.
func (daemon *fakeDaemon) serveEvents(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(w).Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case event := <-daemon.events:
			if !matchesLabels(event.Actor.Attributes, r.URL.Query().Get("filters")) {
				continue
			}
			_ = json.NewEncoder(w).Encode(event)
			_ = http.NewResponseController(w).Flush()
		}
	}
}

func (daemon *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v"+dockerengine.APIVersion)
	if r.Method == http.MethodGet && path == "/events" {
		daemon.serveEvents(w, r)
		return
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && path == "/version":
		writeJSON(w, http.StatusOK, map[string]string{"Version": "fake", "ApiVersion": dockerengine.APIVersion})
	case r.Method == http.MethodGet && path == "/info":
		writeJSON(w, http.StatusOK, map[string]any{"OSType": "linux", "NCPU": daemon.cpuCount, "MemTotal": daemon.memoryTotal})
	case r.Method == http.MethodGet && path == "/images/json":
		listed := []map[string]any{}
		for id, labels := range daemon.builtImages {
			if matchesLabels(labels, r.URL.Query().Get("filters")) {
				listed = append(listed, map[string]any{"Id": id, "Labels": labels})
			}
		}
		writeJSON(w, http.StatusOK, listed)
	case r.Method == http.MethodGet && len(parts) >= 3 && parts[0] == "images" && parts[len(parts)-1] == "json":
		writeJSON(w, http.StatusOK, map[string]string{"Id": daemon.imageID(strings.Join(parts[1:len(parts)-1], "/"))})
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "images":
		delete(daemon.builtImages, parts[1])
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && path == "/volumes":
		listed := []map[string]any{}
		for name, labels := range daemon.volumes {
			if matchesLabels(labels, r.URL.Query().Get("filters")) {
				listed = append(listed, map[string]any{"Name": name, "Labels": labels})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"Volumes": listed})
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "volumes":
		delete(daemon.volumes, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case parts[0] == "networks":
		daemon.serveNetworks(w, r, parts)
	case parts[0] == "containers":
		daemon.serveContainers(w, r, parts)
	default:
		writeDaemonError(w, http.StatusNotImplemented, "fake daemon: %s %s", r.Method, path)
	}
}

func (daemon *fakeDaemon) serveNetworks(w http.ResponseWriter, r *http.Request, parts []string) {
	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		listed := []map[string]any{}
		for _, network := range daemon.networks {
			if matchesLabels(network.labels, r.URL.Query().Get("filters")) {
				listed = append(listed, map[string]any{"Id": network.id, "Name": network.name, "Labels": network.labels})
			}
		}
		writeJSON(w, http.StatusOK, listed)
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "create":
		var body struct {
			Name     string
			Internal bool
			Labels   map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if daemon.network(body.Name) != nil {
			writeDaemonError(w, http.StatusConflict, "network %s exists", body.Name)
			return
		}
		network := &fakeNetwork{id: daemon.nextID("net"), name: body.Name, internal: body.Internal, labels: body.Labels}
		daemon.networks[network.id] = network
		writeJSON(w, http.StatusCreated, map[string]string{"Id": network.id})
	case r.Method == http.MethodGet && len(parts) == 2:
		network := daemon.network(parts[1])
		if network == nil {
			writeDaemonError(w, http.StatusNotFound, "network %s not found", parts[1])
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"Id": network.id, "Name": network.name, "Internal": network.internal, "Labels": network.labels})
	case r.Method == http.MethodDelete && len(parts) == 2:
		network := daemon.network(parts[1])
		if network == nil {
			writeDaemonError(w, http.StatusNotFound, "network %s not found", parts[1])
			return
		}
		for _, container := range daemon.containers {
			if _, attached := container.endpoints[network.id]; container.running && attached {
				writeDaemonError(w, http.StatusForbidden, "network %s has active endpoints", network.name)
				return
			}
		}
		delete(daemon.networks, network.id)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "connect":
		network := daemon.network(parts[1])
		if network == nil {
			writeDaemonError(w, http.StatusNotFound, "network %s not found", parts[1])
			return
		}
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		container := daemon.container(body.Container)
		if container == nil {
			writeDaemonError(w, http.StatusNotFound, "container %s not found", body.Container)
			return
		}
		container.endpoints[network.id] = network.name
		w.WriteHeader(http.StatusOK)
	default:
		writeDaemonError(w, http.StatusNotImplemented, "fake daemon networks: %s %v", r.Method, parts)
	}
}

func (daemon *fakeDaemon) serveContainers(w http.ResponseWriter, r *http.Request, parts []string) {
	switch {
	case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "json":
		listed := []map[string]any{}
		for _, container := range daemon.containers {
			if matchesLabels(container.labels, r.URL.Query().Get("filters")) {
				state := "created"
				if container.running {
					state = "running"
				}
				listed = append(listed, map[string]any{"Id": container.id, "Names": []string{"/" + container.name}, "State": state, "Labels": container.labels})
			}
		}
		writeJSON(w, http.StatusOK, listed)
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "create":
		var body struct {
			Hostname     string
			Image        string
			Labels       map[string]string
			ExposedPorts map[string]struct{}
			HostConfig   struct {
				NetworkMode string
				Memory      int64
				MemorySwap  int64
				NanoCpus    int64
			}
			NetworkingConfig any
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasPrefix(body.HostConfig.NetworkMode, "container:") {
			if len(body.ExposedPorts) > 0 {
				writeDaemonError(w, http.StatusBadRequest, "conflicting options: port exposing and the container type network mode")
				return
			}
			if body.Hostname != "" {
				writeDaemonError(w, http.StatusBadRequest, "conflicting options: hostname and the network mode")
				return
			}
			if body.NetworkingConfig != nil {
				writeDaemonError(w, http.StatusBadRequest, "conflicting options: networking config and the container type network mode")
				return
			}
		}
		name := r.URL.Query().Get("name")
		if daemon.container(name) != nil {
			writeDaemonError(w, http.StatusConflict, "container %s exists", name)
			return
		}
		container := &fakeContainer{id: daemon.nextID("container"), name: name, labels: body.Labels, endpoints: map[string]string{}, reference: body.Image, imageID: daemon.imageID(body.Image), memory: body.HostConfig.Memory, memorySwap: body.HostConfig.MemorySwap, nanoCPUs: body.HostConfig.NanoCpus}
		if network := daemon.network(body.HostConfig.NetworkMode); network != nil {
			container.endpoints[network.id] = network.name
		}
		daemon.containers[container.id] = container
		writeJSON(w, http.StatusCreated, map[string]string{"Id": container.id})
	case len(parts) == 2 && r.Method == http.MethodDelete:
		container := daemon.container(parts[1])
		if container == nil {
			writeDaemonError(w, http.StatusNotFound, "container %s not found", parts[1])
			return
		}
		delete(daemon.containers, container.id)
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3:
		container := daemon.container(parts[1])
		if container == nil {
			writeDaemonError(w, http.StatusNotFound, "container %s not found", parts[1])
			return
		}
		daemon.serveContainerAction(w, r, container, parts[2])
	default:
		writeDaemonError(w, http.StatusNotImplemented, "fake daemon containers: %s %v", r.Method, parts)
	}
}

func (daemon *fakeDaemon) serveContainerAction(w http.ResponseWriter, r *http.Request, container *fakeContainer, action string) {
	switch {
	case r.Method == http.MethodGet && action == "json":
		writeJSON(w, http.StatusOK, daemon.inspectBody(container))
	case r.Method == http.MethodPost && action == "start":
		for networkID := range container.endpoints {
			if daemon.network(networkID) == nil {
				writeDaemonError(w, http.StatusNotFound, "failed to set up container networking: network %s not found", networkID)
				return
			}
		}
		container.running = true
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && action == "stop":
		container.running = false
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && action == "logs":
		if daemon.logs != nil {
			_, _ = w.Write(daemon.logs(r))
			return
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && action == "update":
		if daemon.updateError != nil {
			writeDaemonError(w, http.StatusInternalServerError, "%s", daemon.updateError.Error())
			return
		}
		var body struct {
			Memory     int64
			MemorySwap int64
			NanoCpus   int64
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Memory > 0 {
			container.memory = body.Memory
		}
		if body.MemorySwap > 0 {
			container.memorySwap = body.MemorySwap
		}
		if body.NanoCpus > 0 {
			container.nanoCPUs = body.NanoCpus
		}
		w.WriteHeader(http.StatusOK)
	default:
		writeDaemonError(w, http.StatusNotImplemented, "fake daemon container action: %s %s", r.Method, action)
	}
}
