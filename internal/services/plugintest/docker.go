package plugintest

import (
	"context"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
)

// fakeContainer keeps the simulated state and declared ports of one
// container or compose service.
type fakeContainer struct {
	status      dockerhost.Status
	ports       map[int]bool
	environment map[string]string
}

// fakeDocker implements luaplugin.DockerHost in memory for plugin tests.
// Containers start missing, transition through created/running/exited, and
// OpenHTTP routes container traffic through mockHTTP.
type fakeDocker struct {
	transport  *mockHTTP
	clock      *frozenClock
	mutex      sync.Mutex
	containers map[string]*fakeContainer
	projects   map[string][]string
}

func newFakeDocker(transport *mockHTTP, clock *frozenClock) *fakeDocker {
	return &fakeDocker{
		transport:  transport,
		clock:      clock,
		containers: map[string]*fakeContainer{},
		projects:   map[string][]string{},
	}
}

func fakeTargetKey(pluginID, text string) string {
	return pluginID + "\x00" + text
}

func splitFakeTarget(text string) (string, string) {
	if key, service, ok := strings.Cut(text, "/"); ok {
		return key, service
	}
	return text, ""
}

func portSet(ports []int) map[int]bool {
	set := make(map[int]bool, len(ports))
	for _, port := range ports {
		set[port] = true
	}
	return set
}

func (fake *fakeDocker) ensureLocked(pluginID, key, service string, spec dockerhost.ContainerSpec) dockerhost.Status {
	target := key
	if service != "" {
		target = key + "/" + service
	}
	id := fakeTargetKey(pluginID, target)
	entry, ok := fake.containers[id]
	if !ok {
		entry = &fakeContainer{
			status: dockerhost.Status{Key: key, Service: service, State: "created", Health: "none"},
		}
		fake.containers[id] = entry
	}
	if spec.Image != "" {
		entry.status.Image = spec.Image
	} else if spec.Build != "" {
		entry.status.Image = "build:" + spec.Build
	}
	entry.ports = portSet(spec.Ports)
	entry.environment = map[string]string{}
	for name, value := range spec.Environment {
		entry.environment[name] = value
	}
	return entry.status
}

func (fake *fakeDocker) projectStatusLocked(pluginID, key string) (dockerhost.ProjectStatus, bool) {
	services, ok := fake.projects[fakeTargetKey(pluginID, key)]
	if !ok {
		return dockerhost.ProjectStatus{}, false
	}
	statuses := make(map[string]dockerhost.Status, len(services))
	state := ""
	for _, service := range services {
		entry := fake.containers[fakeTargetKey(pluginID, key+"/"+service)]
		status := dockerhost.Status{Key: key, Service: service, State: dockerhost.StateMissing, Health: "none"}
		if entry != nil {
			status = entry.status
		}
		statuses[service] = status
		switch {
		case state == "":
			state = status.State
		case state != status.State:
			state = dockerhost.StateMixed
		}
	}
	if state == "" {
		state = dockerhost.StateMissing
	}
	return dockerhost.ProjectStatus{Key: key, State: state, Services: statuses}, true
}

func (fake *fakeDocker) Ensure(_ context.Context, policy dockerhost.Policy, key string, spec dockerhost.ContainerSpec) (dockerhost.Status, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return fake.ensureLocked(policy.PluginID, key, "", spec), nil
}

func (fake *fakeDocker) Compose(_ context.Context, policy dockerhost.Policy, key string, project dockerhost.ProjectSpec) (dockerhost.ProjectStatus, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	names := make([]string, 0, len(project.Services))
	for name := range project.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fake.ensureLocked(policy.PluginID, key, name, project.Services[name])
	}
	fake.projects[fakeTargetKey(policy.PluginID, key)] = names
	status, _ := fake.projectStatusLocked(policy.PluginID, key)
	return status, nil
}

func (fake *fakeDocker) Status(_ context.Context, policy dockerhost.Policy, text string) (any, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if !strings.Contains(text, "/") {
		if project, ok := fake.projectStatusLocked(policy.PluginID, text); ok {
			return project, nil
		}
	}
	if entry, ok := fake.containers[fakeTargetKey(policy.PluginID, text)]; ok {
		return entry.status, nil
	}
	key, service := splitFakeTarget(text)
	return dockerhost.Status{Key: key, Service: service, State: dockerhost.StateMissing, Health: "none"}, nil
}

func (fake *fakeDocker) List(_ context.Context, policy dockerhost.Policy) ([]dockerhost.Status, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	prefix := policy.PluginID + "\x00"
	result := []dockerhost.Status{}
	for id, entry := range fake.containers {
		if strings.HasPrefix(id, prefix) {
			result = append(result, entry.status)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Key != result[j].Key {
			return result[i].Key < result[j].Key
		}
		return result[i].Service < result[j].Service
	})
	return result, nil
}

func (fake *fakeDocker) startOneLocked(pluginID, text string) (dockerhost.Status, error) {
	entry, ok := fake.containers[fakeTargetKey(pluginID, text)]
	if !ok {
		return dockerhost.Status{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	entry.status.State = "running"
	entry.status.Health = "healthy"
	entry.status.StartedAt = fake.clock.Now().UTC().Format(time.RFC3339)
	return entry.status, nil
}

func (fake *fakeDocker) Start(_ context.Context, policy dockerhost.Policy, text string) (any, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if !strings.Contains(text, "/") {
		if services, ok := fake.projects[fakeTargetKey(policy.PluginID, text)]; ok {
			for _, service := range services {
				if _, err := fake.startOneLocked(policy.PluginID, text+"/"+service); err != nil {
					return nil, err
				}
			}
			status, _ := fake.projectStatusLocked(policy.PluginID, text)
			return status, nil
		}
	}
	return fake.startOneLocked(policy.PluginID, text)
}

func (fake *fakeDocker) stopOneLocked(pluginID, text string) (dockerhost.Status, error) {
	entry, ok := fake.containers[fakeTargetKey(pluginID, text)]
	if !ok {
		return dockerhost.Status{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	entry.status.State = "exited"
	entry.status.Health = "none"
	entry.status.StartedAt = ""
	return entry.status, nil
}

func (fake *fakeDocker) Stop(_ context.Context, policy dockerhost.Policy, text string, _ int) (any, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if !strings.Contains(text, "/") {
		if services, ok := fake.projects[fakeTargetKey(policy.PluginID, text)]; ok {
			for _, service := range services {
				if _, err := fake.stopOneLocked(policy.PluginID, text+"/"+service); err != nil {
					return nil, err
				}
			}
			status, _ := fake.projectStatusLocked(policy.PluginID, text)
			return status, nil
		}
	}
	return fake.stopOneLocked(policy.PluginID, text)
}

func (fake *fakeDocker) Remove(_ context.Context, policy dockerhost.Policy, text string, _ bool) error {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if !strings.Contains(text, "/") {
		projectID := fakeTargetKey(policy.PluginID, text)
		if services, ok := fake.projects[projectID]; ok {
			for _, service := range services {
				delete(fake.containers, fakeTargetKey(policy.PluginID, text+"/"+service))
			}
			delete(fake.projects, projectID)
			return nil
		}
	}
	delete(fake.containers, fakeTargetKey(policy.PluginID, text))
	return nil
}

func (fake *fakeDocker) Logs(_ context.Context, policy dockerhost.Policy, text string, _ int) (string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if _, ok := fake.containers[fakeTargetKey(policy.PluginID, text)]; !ok {
		return "", &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	return "", nil
}

func (fake *fakeDocker) PutBlob(_ context.Context, policy dockerhost.Policy, text, _ string, content io.Reader, _ int64) error {
	fake.mutex.Lock()
	_, ok := fake.containers[fakeTargetKey(policy.PluginID, text)]
	fake.mutex.Unlock()
	if !ok {
		return &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	_, err := io.Copy(io.Discard, content)
	return err
}

func (fake *fakeDocker) RunCommand(_ context.Context, policy dockerhost.Policy, text string, _ []string, _ dockerhost.CommandOptions) (dockerhost.CommandResult, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	entry, ok := fake.containers[fakeTargetKey(policy.PluginID, text)]
	if !ok {
		return dockerhost.CommandResult{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	if entry.status.State != "running" {
		return dockerhost.CommandResult{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotRunning, Message: "container " + text + " is not running"}
	}
	return dockerhost.CommandResult{ExitCode: 0}, nil
}

func (fake *fakeDocker) waitOneLocked(pluginID, text string, port int) (dockerhost.Status, error) {
	entry, ok := fake.containers[fakeTargetKey(pluginID, text)]
	if !ok {
		return dockerhost.Status{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	if entry.status.State != "running" {
		return dockerhost.Status{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotRunning, Message: "container " + text + " is not running"}
	}
	if port > 0 && len(entry.ports) > 0 && !entry.ports[port] {
		return dockerhost.Status{}, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "port " + strconv.Itoa(port) + " is not in the ports of " + text}
	}
	return entry.status, nil
}

func (fake *fakeDocker) Wait(_ context.Context, policy dockerhost.Policy, text string, port int, _ time.Duration) (any, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if !strings.Contains(text, "/") {
		if services, ok := fake.projects[fakeTargetKey(policy.PluginID, text)]; ok {
			for _, service := range services {
				if _, err := fake.waitOneLocked(policy.PluginID, text+"/"+service, 0); err != nil {
					return nil, err
				}
			}
			status, _ := fake.projectStatusLocked(policy.PluginID, text)
			return status, nil
		}
	}
	return fake.waitOneLocked(policy.PluginID, text, port)
}

type fakeContainerTransport struct {
	fake     *fakeDocker
	pluginID string
	target   string
	port     int
}

func (transport fakeContainerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.fake.mutex.Lock()
	entry, ok := transport.fake.containers[fakeTargetKey(transport.pluginID, transport.target)]
	var fault *dockerhost.Fault
	switch {
	case !ok:
		fault = &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + transport.target + " does not exist"}
	case entry.status.State != "running":
		fault = &dockerhost.Fault{Reason: dockerhost.ReasonNotRunning, Message: "container " + transport.target + " is not running"}
	case len(entry.ports) > 0 && !entry.ports[transport.port]:
		fault = &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "port " + strconv.Itoa(transport.port) + " is not in the ports of " + transport.target}
	}
	transport.fake.mutex.Unlock()
	if fault != nil {
		return nil, fault
	}
	return transport.fake.transport.RoundTrip(request)
}

func (fake *fakeDocker) OpenHTTP(policy dockerhost.Policy, text string, port int, timeout time.Duration) (dockerhost.ContainerHTTP, error) {
	key, service := splitFakeTarget(text)
	host := key
	if service != "" {
		host = service
	}
	return dockerhost.ContainerHTTP{
		Client: &http.Client{
			Transport: fakeContainerTransport{fake: fake, pluginID: policy.PluginID, target: text, port: port},
			Timeout:   timeout,
		},
		BaseURL: "http://" + net.JoinHostPort(host, strconv.Itoa(port)),
	}, nil
}

func (fake *fakeDocker) ContainerEnvironment(_ context.Context, policy dockerhost.Policy, text string) (map[string]string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	entry, ok := fake.containers[fakeTargetKey(policy.PluginID, text)]
	if !ok {
		return nil, &dockerhost.Fault{Reason: dockerhost.ReasonNotFound, Message: "container " + text + " does not exist"}
	}
	if entry.status.State != "running" {
		return nil, &dockerhost.Fault{Reason: dockerhost.ReasonNotRunning, Message: "container " + text + " is not running"}
	}
	environment := map[string]string{}
	for name, value := range entry.environment {
		environment[name] = value
	}
	return environment, nil
}

func (fake *fakeDocker) Connection(_ context.Context) (dockerhost.ConnectionSettings, error) {
	return dockerhost.ConnectionSettings{Endpoint: "fake://docker"}, nil
}

func (fake *fakeDocker) Refresh(_ dockerhost.Policy, _ bool) {}

func (fake *fakeDocker) StopPlugin(_ context.Context, pluginID string) error {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	prefix := pluginID + "\x00"
	for id, entry := range fake.containers {
		if strings.HasPrefix(id, prefix) {
			entry.status.State = "exited"
			entry.status.Health = "none"
			entry.status.StartedAt = ""
		}
	}
	return nil
}

func (fake *fakeDocker) HostCapacity(context.Context) (float64, int64, error) {
	return 8, 16 << 30, nil
}

func (fake *fakeDocker) GPUCapable(context.Context) (bool, error) {
	return false, nil
}

func (fake *fakeDocker) ApplyResources(context.Context, dockerhost.Policy) error {
	return nil
}

func (fake *fakeDocker) RemovePlugin(_ context.Context, pluginID string) error {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	prefix := pluginID + "\x00"
	for id := range fake.containers {
		if strings.HasPrefix(id, prefix) {
			delete(fake.containers, id)
		}
	}
	for id := range fake.projects {
		if strings.HasPrefix(id, prefix) {
			delete(fake.projects, id)
		}
	}
	return nil
}
