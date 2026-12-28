package dockerhost

import (
	"fmt"
	"math"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/dockerengine"
)

func TestValidationRejectsNonFiniteFloats(t *testing.T) {
	var directives Directives
	if err := directives.Apply("cpu_limit", "NaN"); err == nil {
		t.Fatal("expected @docker.cpu_limit NaN to be rejected")
	}
	var directivesInf Directives
	if err := directivesInf.Apply("cpu_limit", "Inf"); err == nil {
		t.Fatal("expected @docker.cpu_limit Inf to be rejected")
	}

	base := Directives{
		Images:        []string{"alpine:latest"},
		MemoryLimitMB: 256,
		CPULimit:      2,
		PidsLimit:     64,
		ShmLimitMB:    64,
	}
	policy := Policy{PluginID: "p", Directives: base}
	spec := ContainerSpec{Image: "alpine:latest", CPULimit: math.NaN()}
	if err := validateContainer(&spec, policy, "container", "container"); err == nil {
		t.Fatal("expected NaN cpu_limit in container spec to be rejected")
	}
	spec = ContainerSpec{Image: "alpine:latest", CPULimit: math.Inf(1)}
	if err := validateContainer(&spec, policy, "container", "container"); err == nil {
		t.Fatal("expected Inf cpu_limit in container spec to be rejected")
	}
	health := &HealthSpec{Command: []string{"true"}, IntervalSeconds: math.NaN()}
	if err := validateHealth(health, "container"); err == nil {
		t.Fatal("expected NaN health interval to be rejected")
	}

	for _, bad := range []string{"NaN", "Inf", "999999999g"} {
		doc := fmt.Sprintf("services:\n  app:\n    image: alpine:latest\n    deploy:\n      resources:\n        limits:\n          memory: %s\n", bad)
		if _, err := ParseCompose(doc, nil, policy); err == nil {
			t.Fatalf("expected compose memory limit %q to be rejected", bad)
		}
	}
	doc := "services:\n  app:\n    image: alpine:latest\n    deploy:\n      resources:\n        limits:\n          cpus: NaN\n"
	if _, err := ParseCompose(doc, nil, policy); err == nil {
		t.Fatal("expected compose cpus NaN to be rejected")
	}
}

func TestRecordProgressCapsTrackedLayers(t *testing.T) {
	service := &Service{}
	task := &imageTask{}
	for i := 0; i < maximumTrackedLayers+200; i++ {
		event := dockerengine.ProgressEvent{LayerID: fmt.Sprintf("layer-%d", i)}
		event.ProgressDetail.Current = 1
		event.ProgressDetail.Total = 10
		service.recordProgress(task, event)
	}
	if len(task.layers) != maximumTrackedLayers {
		t.Fatalf("expected task.layers capped at %d, got %d", maximumTrackedLayers, len(task.layers))
	}
}
