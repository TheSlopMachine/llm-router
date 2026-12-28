package luaplugin

import (
	"strings"
	"testing"
)

const ceilingDockerPlugin = `
local plugin = require("plugin")
plugin.manifest {
  id = "test/ceiling",
  name = "Ceiling",
  version = "1.0.0",
  api = "3.0",
  hosts = { "docker.example" },
  docker = {
    images = { server = "ghcr.io/example/server:1@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "64MiB", cpu = 1 },
  },
}
plugin.provider("ceiling", { chat = function(ctx, request, reply) reply:finish("stop") end })
`

const configurableDockerPlugin = `
local plugin = require("plugin")
plugin.manifest {
  id = "test/budget",
  name = "Budget",
  version = "1.0.0",
  api = "3.0",
  hosts = { "docker.example" },
  docker = {
    images = {
      llama = "ghcr.io/example/llama:1@sha256:0000000000000000000000000000000000000000000000000000000000000000",
      egress = "ghcr.io/example/egress:1@sha256:0000000000000000000000000000000000000000000000000000000000000000",
    },
    limits = { memory = "16GiB", cpu = 8, configurable = true, containers = 3 },
    allocation = {
      ["llama-cpp-1"] = { memory = { minimum = "1GiB", share = "50%" }, cpu = { minimum = 1, share = "50%" } },
      ["llama-cpp-2"] = { memory = { minimum = "1GiB", share = "50%" }, cpu = { minimum = 1, share = "50%" } },
      egress = { memory = { minimum = "128MiB" }, cpu = { minimum = 0.1 } },
    },
  },
}
plugin.provider("budget", { chat = function(ctx, request, reply) reply:finish("stop") end })
`

const composeAllocationPlugin = `
local plugin = require("plugin")
plugin.manifest {
  id = "test/compose-budget",
  name = "Compose budget",
  version = "1.0.0",
  api = "3.0",
  hosts = { "docker.example" },
  docker = {
    images = { server = "ghcr.io/example/server:1@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "2GiB", cpu = 2, configurable = true },
    allocation = {
      stack = {
        services = {
          api = { memory = { minimum = "512MiB", share = "50%" }, cpu = { minimum = 0.5, share = "50%" } },
          worker = { memory = { minimum = "512MiB", share = "50%" }, cpu = { minimum = 0.5, share = "50%" } },
        },
      },
    },
  },
}
plugin.provider("compose-budget", { chat = function(ctx, request, reply) reply:finish("stop") end })
`

func TestDockerManifestKeepsCeilingWithoutConfigurable(t *testing.T) {
	if PluginAPIVersion.String() != "3.0.0" {
		t.Fatalf("PluginAPIVersion = %s, want 3.0.0", PluginAPIVersion.String())
	}
	manifest, err := ParseManifest([]byte(ceilingDockerPlugin))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if manifest.Docker.Limits.Configurable || len(manifest.Docker.Allocation) != 0 {
		t.Fatalf("ceiling plugin opted in: %+v", manifest.Docker)
	}
	policy, declared := manifest.DockerPolicy(manifest.ID)
	if !declared || policy.Configurable {
		t.Fatalf("policy = %+v declared=%v", policy, declared)
	}
}

func TestDockerManifestAcceptsConfigurableAllocation(t *testing.T) {
	manifest, err := ParseManifest([]byte(configurableDockerPlugin))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if !manifest.Docker.Limits.Configurable {
		t.Fatal("configurable was not read")
	}
	if len(FlattenAllocation(manifest.Docker.Allocation)) != 3 {
		t.Fatalf("allocation = %+v", manifest.Docker.Allocation)
	}
}

func TestDockerManifestAcceptsComposeAllocation(t *testing.T) {
	manifest, err := ParseManifest([]byte(composeAllocationPlugin))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	flattened := FlattenAllocation(manifest.Docker.Allocation)
	if _, ok := flattened["stack/api"]; !ok {
		t.Fatalf("flattened = %v", flattened)
	}
}

func TestDockerManifestRejectsUnknownAndIncompleteAllocation(t *testing.T) {
	unknown := strings.Replace(configurableDockerPlugin, "cpu = 8, configurable = true", "cpu = 8, configurable = true, extra = 1", 1)
	if _, err := ParseManifest([]byte(unknown)); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("unknown field: %v", err)
	}
	missing := strings.Replace(configurableDockerPlugin, "allocation = {", "missing_allocation = {", 1)
	if _, err := ParseManifest([]byte(missing)); err == nil {
		t.Fatal("configurable without allocation succeeded")
	}
	orphan := strings.Replace(ceilingDockerPlugin, `limits = { memory = "64MiB", cpu = 1 },`, `limits = { memory = "64MiB", cpu = 1 }, allocation = { server = { memory = { minimum = "16MiB" }, cpu = { minimum = 0.1 } } },`, 1)
	if _, err := ParseManifest([]byte(orphan)); err == nil {
		t.Fatal("allocation without configurable succeeded")
	}
}

func TestDockerPermissionsWidenOnOptInAndRaisedMinima(t *testing.T) {
	ceiling, err := ParseManifest([]byte(ceilingDockerPlugin))
	if err != nil {
		t.Fatal(err)
	}
	optIn, err := ParseManifest([]byte(strings.Replace(configurableDockerPlugin, `id = "test/budget"`, `id = "test/ceiling"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if !optIn.Permissions(nil).Widens(ceiling.Permissions(nil)) {
		t.Fatal("turning configurable on did not widen")
	}
	raised := strings.Replace(configurableDockerPlugin, `minimum = "1GiB"`, `minimum = "2GiB"`, 1)
	raisedManifest, err := ParseManifest([]byte(raised))
	if err != nil {
		t.Fatal(err)
	}
	base, err := ParseManifest([]byte(configurableDockerPlugin))
	if err != nil {
		t.Fatal(err)
	}
	if !raisedManifest.Permissions(nil).Widens(base.Permissions(nil)) {
		t.Fatal("raised minima did not widen")
	}
	if ceiling.Permissions(nil).Digest == optIn.Permissions(nil).Digest {
		t.Fatal("digest ignored configurable and allocation")
	}
}
