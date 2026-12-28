package router

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

// statefulFixture answers a Responses request with what it received: the
// key it used, the previous response id, and the text of every input item.
func statefulFixture(state string) mockplugin.Fixture {
	return mockplugin.Fixture{TypeKey: "stateful", Models: []string{"m"}, Source: `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/stateful", name = "Stateful", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local calls = 0
plugin.provider("stateful", {
  credentials = { ui.raw_json_form },
  responses_state = "` + state + `",
  models = { { name = "m" } },
  test_credential = function(ctx, credential) return "healthy" end,
  responses = function(ctx, request, reply)
    local usable = ctx.credentials:usable { model = request.model }
    local texts = {}
    for _, item in ipairs(request.input) do
      local content = item.content
      if type(content) == "table" then content = content[1].text end
      texts[#texts + 1] = item.role .. "=" .. content
    end
    calls = calls + 1
    reply:event { type = "response.output_text.delta", delta = usable[1].data.api_key .. "/" .. (request.previous_response_id or "none") .. "/" .. table.concat(texts, ",") }
    reply:event { type = "response.completed", response = { id = "upstream_" .. calls, status = "completed" } }
  end,
})
`}
}

func continuedRequest(model, input, previous string) *models.ResponseRequest {
	request := responseRequest(model, input)
	request.PreviousResponseID = previous
	return request
}

func createText(t *testing.T, service *Service, request *models.ResponseRequest) (string, string) {
	t.Helper()
	output, err := service.CreateResponse(context.Background(), request, nil)
	if err != nil {
		t.Fatalf("create response: %v", err)
	}
	if len(output.Output) != 1 {
		t.Fatalf("output: %+v", output.Output)
	}
	return output.ID, output.Output[0].Text
}

func TestRouterStateExpandsThePreviousResponses(t *testing.T) {
	service, _, _, providerID := setupLuaRouter(t, statefulFixture("router"))
	model := providerID + "/m"
	first, text := createText(t, service, responseRequest(model, "one"))
	if text != "test-key/none/user=one" {
		t.Fatalf("first turn: %q", text)
	}
	second, _ := createText(t, service, continuedRequest(model, "two", first))
	_, text = createText(t, service, continuedRequest(model, "three", second))
	want := "test-key/none/user=one,assistant=test-key/none/user=one,user=two,assistant=test-key/none/user=one,assistant=test-key/none/user=one,user=two,user=three"
	if text != want {
		t.Fatalf("third turn:\n got %q\nwant %q", text, want)
	}
}

func TestUpstreamStateContinuesTheUpstreamResponse(t *testing.T) {
	service, credentials, _, providerID := setupLuaRouter(t, statefulFixture("upstream"))
	model := providerID + "/m"
	first, _ := createText(t, service, responseRequest(model, "one"))

	// A second credential that would be tried first must not get a response
	// another account holds.
	if _, err := credentials.Add(context.Background(), credential.AddOptions{
		ProviderID: providerID, Label: "Other", Data: map[string]any{"api_key": "other-key"},
	}); err != nil {
		t.Fatalf("add credential: %v", err)
	}
	second, text := createText(t, service, continuedRequest(model, "two", first))
	if text != "test-key/upstream_1/user=two" {
		t.Fatalf("second turn: %q", text)
	}
	if _, text = createText(t, service, continuedRequest(model, "three", second)); text != "test-key/upstream_2/user=three" {
		t.Fatalf("third turn: %q", text)
	}
}

func TestUpstreamStateSendsTheHistoryWhenTheAccountIsGone(t *testing.T) {
	service, credentials, _, providerID := setupLuaRouter(t, statefulFixture("upstream"))
	ctx := context.Background()
	model := providerID + "/m"
	first, _ := createText(t, service, responseRequest(model, "one"))

	stored, err := credentials.ListByProvider(ctx, providerID)
	if err != nil || len(stored) != 1 {
		t.Fatalf("credentials: %v %v", stored, err)
	}
	if _, err := credentials.Add(ctx, credential.AddOptions{
		ProviderID: providerID, Label: "Other", Data: map[string]any{"api_key": "other-key"},
	}); err != nil {
		t.Fatalf("add credential: %v", err)
	}
	if err := credentials.Delete(ctx, stored[0].ID); err != nil {
		t.Fatalf("delete credential: %v", err)
	}
	_, text := createText(t, service, continuedRequest(model, "two", first))
	if text != "other-key/none/user=one,assistant=test-key/none/user=one,user=two" {
		t.Fatalf("second turn: %q", text)
	}
}

func TestConversationKeepsEveryTurn(t *testing.T) {
	service, _, _, providerID := setupLuaRouter(t, statefulFixture("upstream"))
	ctx := context.Background()
	conversation, err := service.CreateConversation(ctx, "", nil, []models.ResponseInputItem{
		{Type: "message", Role: "user", Content: json.RawMessage(`"zero"`)},
	})
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	request := responseRequest(providerID+"/m", "one")
	request.ConversationID = conversation.ID
	if _, text := createText(t, service, request); text != "test-key/none/user=zero,user=one" {
		t.Fatalf("first turn: %q", text)
	}
	if _, text := createText(t, service, request); !strings.HasSuffix(text, "user=one,assistant=test-key/none/user=zero,user=one,user=one") {
		t.Fatalf("second turn: %q", text)
	}
	items, err := service.ListConversationItems(ctx, conversation.ID, nil)
	if err != nil || len(items) != 5 {
		t.Fatalf("items: %d %v", len(items), err)
	}

	request.PreviousResponseID = "resp_any"
	var refused *models.ProviderError
	if _, err := service.CreateResponse(ctx, request, nil); !errors.As(err, &refused) || refused.StatusCode != 400 {
		t.Fatalf("both ids: %v", err)
	}
}

func TestRouterStateRejectsPreviousResponseCycle(t *testing.T) {
	service, _, _, providerID := setupLuaRouter(t, statefulFixture("router"))
	model := providerID + "/m"
	first, _ := createText(t, service, responseRequest(model, "one"))
	second, _ := createText(t, service, continuedRequest(model, "two", first))
	record, err := service.responseService.Get(context.Background(), first, models.ResponseRecordResponse)
	if err != nil {
		t.Fatalf("load first: %v", err)
	}
	record.RefID = second
	if err := service.responseService.Update(context.Background(), record); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	_, err = service.CreateResponse(context.Background(), continuedRequest(model, "three", second), nil)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle walk: %v", err)
	}
}
