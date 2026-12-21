package luaplugin

import (
	"context"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const dockerSpecPlugin = `
local plugin = require("plugin")

plugin.manifest {
  id = "test/docker-spec",
  name = "Docker spec",
  version = "1.0.0",
  api = "3.0",
  hosts = { "docker.example" },
  docker = {
    images = { server = "ghcr.io/example/server:1.0.0@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "64MiB", cpu = 1 },
  },
}

plugin.provider("docker-spec", {
  models = { { name = "declared" }, { name = "undeclared" } },
  chat = function(ctx, request, reply)
    ctx.docker:container("server", { image = request.model == "declared" and "server" or "other", restart = "on_failure" })
    reply:text("built")
  end,
})
`

func TestContainerImageNamesResolve(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, dockerSpecPlugin)
	declared := HandlerMeta{TypeKey: "docker-spec", Model: models.ModelId("docker-spec/declared")}
	request := chatRequest("hi")
	request.Model = declared.Model
	if _, err := service.Complete(context.Background(), declared, request); err != nil {
		t.Fatalf("declared image name: %v", err)
	}
	undeclared := HandlerMeta{TypeKey: "docker-spec", Model: models.ModelId("docker-spec/undeclared")}
	request = chatRequest("hi")
	request.Model = undeclared.Model
	_, err := service.Complete(context.Background(), undeclared, request)
	if err == nil || !strings.Contains(err.Error(), "docker.images") {
		t.Fatalf("expected an undeclared image name to fail, got %v", err)
	}
}
