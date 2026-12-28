package luaplugin

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const allPlugin = `
local plugin = require("plugin")
plugin.manifest { id = "test/all", name = "All", version = "1.0.0", api = "3.0", hosts = { "api.all.example" } }
plugin.provider("all", {
  models = { { name = "chat" } },
  chat = function(ctx, request, reply)
    local client = ctx.http
    local results = client:all({
      { method = "GET", url = "https://api.all.example/a" },
      { method = "GET", url = "https://api.all.example/b" },
    })
    reply:text(results[1].body .. results[2].body)
    reply:finish("stop")
  end,
})
`

func TestClientAllHoldsResponsesUntilClose(t *testing.T) {
	service := newService(nil)
	service.SetMockTransport(&mockUpstream{reply: func(request *http.Request) *http.Response {
		return answer(200, "text/plain", request.URL.Path, nil)
	}})
	installTestRecord(t, service, allPlugin)
	meta := HandlerMeta{TypeKey: "all", Model: models.ModelId("all/chat")}
	response, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{
		Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	text := response.Choices[0].Message.Content
	if !strings.Contains(text, "/a") || !strings.Contains(text, "/b") {
		t.Fatalf("all bodies = %q", text)
	}
}
