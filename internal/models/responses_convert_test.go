package models

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

// codexToolHistoryBody mirrors the input Codex 0.162 resends on a later turn: developer
// and user context, one shell call with its output, the assistant reply, and the next
// user turn. Codex resends the full history each turn and leaves previous_response_id unset.
const codexToolHistoryBody = `{
  "model": "harness-mock/codex-harness",
  "input": [
    {"type":"message","role":"developer","content":[{"type":"input_text","text":"You are a coding agent."}]},
    {"type":"message","role":"user","content":[{"type":"input_text","text":"PHASE 1 run=ci-1: create phase1.txt"}]},
    {"type":"function_call","id":"fc_call_1","call_id":"call_1","name":"exec_command","arguments":"{\"cmd\":\"echo phase-1 ok > phase1.txt\"}"},
    {"type":"function_call_output","call_id":"call_1","output":"Process exited with code 0\nOutput:\n"},
    {"type":"reasoning","summary":[]},
    {"type":"message","role":"assistant","content":[{"type":"output_text","text":"PHASE 1 COMPLETE","annotations":[]}]},
    {"type":"message","role":"user","content":[{"type":"input_text","text":"PHASE 2 run=ci-1: read phase1.txt"}]}
  ],
  "tools": [{"type":"function","name":"exec_command","description":"run","parameters":{"type":"object"}}],
  "stream": true
}`

func decodeResponseRequest(t *testing.T, raw string) ResponseRequest {
	t.Helper()
	var request ResponseRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	return request
}

func chatMessages(t *testing.T, request ResponseRequest) []ChatMessage {
	t.Helper()
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	return chat.Messages
}

func TestResponseRequestToChatKeepsToolHistory(t *testing.T) {
	request := decodeResponseRequest(t, codexToolHistoryBody)
	messages := chatMessages(t, request)

	gotRoles := make([]string, 0, len(messages))
	for _, message := range messages {
		gotRoles = append(gotRoles, message.Role)
	}
	wantRoles := []string{"system", "user", "assistant", "tool", "assistant", "user"}
	if !reflect.DeepEqual(gotRoles, wantRoles) {
		t.Fatalf("roles: got %v want %v", gotRoles, wantRoles)
	}

	calls := messages[2].ToolCalls
	if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Function.Name != "exec_command" ||
		calls[0].Function.Arguments != `{"cmd":"echo phase-1 ok > phase1.txt"}` {
		t.Fatalf("tool call: %+v", calls)
	}
	if messages[3].ToolCallID != "call_1" || messages[3].Content != "Process exited with code 0\nOutput:\n" {
		t.Fatalf("tool result: %+v", messages[3])
	}
	if messages[4].Content != "PHASE 1 COMPLETE" {
		t.Fatalf("assistant reply lost its text: %+v", messages[4])
	}
	if messages[5].Content != "PHASE 2 run=ci-1: read phase1.txt" {
		t.Fatalf("next user turn: %+v", messages[5])
	}
}

func TestResponseRequestToChatMapsDeveloperToSystem(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":[{"type":"message","role":"developer","content":"rules"}]}`)
	messages := chatMessages(t, request)
	if len(messages) != 1 || messages[0].Role != "system" || messages[0].Content != "rules" {
		t.Fatalf("developer turn: %+v", messages)
	}
}

func TestResponseRequestToChatFunctionOutputArrayText(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":[
		{"type":"function_call","call_id":"call_2","name":"exec_command","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_2","output":[{"type":"input_text","text":"first"},{"type":"input_text","text":"second"}]}
	]}`)
	messages := chatMessages(t, request)
	if len(messages) != 2 || messages[1].Role != "tool" || messages[1].Content != "first\nsecond" || len(messages[1].ContentParts) != 0 {
		t.Fatalf("array output: %+v", messages)
	}
}

func TestResponseRequestToChatFunctionOutputCarriesAttachments(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":[
		{"type":"function_call","call_id":"call_3","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_3","output":[
			{"type":"input_text","text":"Showing binary file of type image/png"},
			{"type":"input_image","image_url":"data:image/png;base64,iVBO"},
			{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,JVBE"}
		]}
	]}`)
	messages := chatMessages(t, request)
	if len(messages) != 2 || messages[1].Role != "tool" || messages[1].ToolCallID != "call_3" {
		t.Fatalf("tool message: %+v", messages)
	}
	parts := messages[1].ContentParts
	if len(parts) != 3 || parts[0].Text != "Showing binary file of type image/png" ||
		parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,iVBO" ||
		parts[2].File == nil || parts[2].File.Filename != "a.pdf" {
		t.Fatalf("parts: %+v", parts)
	}
}

func TestResponseRequestToChatCarriesAttachments(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":[{"type":"message","role":"user","content":[
		{"type":"input_text","text":"compare"},
		{"type":"input_image","image_url":"data:image/png;base64,iVBO"},
		{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,JVBE"},
		{"type":"input_file","filename":"b.txt","file_data":"data:text/plain;base64,aGk="}
	]}]}`)
	messages := chatMessages(t, request)
	if len(messages) != 1 || messages[0].Content != "compare" {
		t.Fatalf("message: %+v", messages)
	}
	parts := messages[0].ContentParts
	if len(parts) != 4 || parts[0].Text != "compare" || parts[1].ImageURL == nil ||
		parts[2].File == nil || parts[2].File.Filename != "a.pdf" || parts[3].File == nil || parts[3].File.Filename != "b.txt" {
		t.Fatalf("parts: %+v", parts)
	}
}

func TestResponseRequestToChatRejectsUncarriedAttachments(t *testing.T) {
	for name, block := range map[string]string{
		"file_id":       `{"type":"input_file","file_id":"file-1"}`,
		"file_url":      `{"type":"input_file","file_url":"https://example.com/a.pdf"}`,
		"image file_id": `{"type":"input_image","file_id":"file-1"}`,
		"plain base64":  `{"type":"input_file","file_data":"JVBE"}`,
	} {
		request := decodeResponseRequest(t, `{"model":"m/x","input":[{"type":"message","role":"user","content":[`+block+`]}]}`)
		if _, err := request.ToChat(); !errors.Is(err, ErrInvalidAttachment) {
			t.Fatalf("%s: got %v, want ErrInvalidAttachment", name, err)
		}
	}
}

func TestResponseObjectFromChatCarriesCallIdentifiers(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":"hi"}`)
	chat := &ChatCompletionResponse{Choices: []ChatCompletionChoice{{Message: ChatMessage{
		ToolCalls: []ChatToolCall{{ID: "call_9", Type: "function", Function: ChatToolFunction{Name: "exec_command", Arguments: `{"cmd":"ls"}`}}},
	}}}}
	response := ResponseObjectFromChat("resp_1", &request, chat)
	if len(response.Output) != 1 {
		t.Fatalf("output: %+v", response.Output)
	}
	item := response.Output[0]
	if item.Type != "function_call" || item.CallID != "call_9" || item.Arguments != `{"cmd":"ls"}` || item.Name != "exec_command" {
		t.Fatalf("function_call item: %+v", item)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode item: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode item: %v", err)
	}
	if fields["call_id"] != "call_9" || fields["arguments"] != `{"cmd":"ls"}` {
		t.Fatalf("wire fields: %s", encoded)
	}
}

func TestResponseObjectFromChatMessageHasOutputTextContent(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":"hi"}`)
	chat := &ChatCompletionResponse{Choices: []ChatCompletionChoice{{Message: ChatMessage{Content: "hello"}}}}
	response := ResponseObjectFromChat("resp_2", &request, chat)
	if len(response.Output) != 1 {
		t.Fatalf("output: %+v", response.Output)
	}
	item := response.Output[0]
	if item.Role != "assistant" || item.Text != "hello" || len(item.Content) != 1 ||
		item.Content[0].Type != "output_text" || item.Content[0].Text != "hello" {
		t.Fatalf("message item: %+v", item)
	}
}

func TestResponseStreamEventsSequence(t *testing.T) {
	request := decodeResponseRequest(t, `{"model":"m/x","input":"hi"}`)
	chat := &ChatCompletionResponse{Choices: []ChatCompletionChoice{{Message: ChatMessage{
		Content:   "working",
		ToolCalls: []ChatToolCall{{ID: "call_5", Type: "function", Function: ChatToolFunction{Name: "exec_command", Arguments: `{"cmd":"pwd"}`}}},
	}}}}
	response := ResponseObjectFromChat("resp_3", &request, chat)

	events := ResponseStreamEvents(response)
	var names []string
	for _, event := range events {
		names = append(names, event.Name)
		if event.Data["type"] != event.Name {
			t.Fatalf("payload type %v does not match event %s", event.Data["type"], event.Name)
		}
		if _, err := json.Marshal(event.Data); err != nil {
			t.Fatalf("payload of %s does not encode: %v", event.Name, err)
		}
	}
	wantNames := []string{
		"response.created",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.completed",
	}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("event order:\n got %v\nwant %v", names, wantNames)
	}

	created := events[0].Data["response"].(ResponseObject)
	if created.Status != "in_progress" || len(created.Output) != 0 {
		t.Fatalf("created snapshot: %+v", created)
	}
	addedMessageJSON, err := json.Marshal(events[1].Data)
	if err != nil {
		t.Fatalf("marshal message output_item.added: %v", err)
	}
	var addedMessage map[string]any
	if err := json.Unmarshal(addedMessageJSON, &addedMessage); err != nil {
		t.Fatalf("decode message output_item.added: %v", err)
	}
	messageItem, ok := addedMessage["item"].(map[string]any)
	if !ok {
		t.Fatalf("missing item in output_item.added: %s", addedMessageJSON)
	}
	contentField, hasContent := messageItem["content"].([]any)
	if !hasContent || len(contentField) != 0 {
		t.Fatalf("message output_item.added must include content: []: %s", addedMessageJSON)
	}
	addedCallJSON, err := json.Marshal(events[7].Data)
	if err != nil {
		t.Fatalf("marshal function_call output_item.added: %v", err)
	}
	var addedCall map[string]any
	if err := json.Unmarshal(addedCallJSON, &addedCall); err != nil {
		t.Fatalf("decode function_call output_item.added: %v", err)
	}
	if _, hasCallContent := addedCall["item"].(map[string]any)["content"]; hasCallContent {
		t.Fatalf("function_call output_item.added must omit content: %s", addedCallJSON)
	}
	argumentsDelta := events[8]
	if argumentsDelta.Data["delta"] != `{"cmd":"pwd"}` {
		t.Fatalf("arguments delta: %+v", argumentsDelta.Data)
	}
	finalCall := events[10].Data["item"].(ResponseOutputItem)
	if finalCall.Type != "function_call" || finalCall.CallID != "call_5" || finalCall.Arguments != `{"cmd":"pwd"}` {
		t.Fatalf("closed function call: %+v", finalCall)
	}
}

func TestResponseRequestCustomToolsRoundTrip(t *testing.T) {
	raw := `{
		"model": "m/x",
		"tools": [
			{"type": "custom", "name": "exec", "description": "run js", "format": {"type": "text"}},
			{"type": "custom", "name": "apply_patch", "description": "patch files", "format": {"type": "grammar", "syntax": "lark", "definition": "start: TEXT"}}
		],
		"tool_choice": {"type": "custom", "name": "exec"},
		"input": [
			{"type": "message", "role": "user", "content": "hi"},
			{"type": "custom_tool_call", "id": "ctc_1", "call_id": "call_1", "name": "exec", "input": "text('ok')"},
			{"type": "custom_tool_call_output", "call_id": "call_1", "output": [
				{"type": "input_text", "text": "done"},
				{"type": "input_image", "image_url": "data:image/png;base64,iVBO"}
			]}
		]
	}`
	request := decodeResponseRequest(t, raw)
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Tools) != 2 || chat.Tools[0].Function.Name != "exec" || chat.Tools[1].Function.Name != "apply_patch" {
		t.Fatalf("tools: %+v", chat.Tools)
	}
	if !reflect.DeepEqual(chat.Tools[0].Function.Parameters["required"], []string{"input"}) {
		t.Fatalf("custom tool params: %+v", chat.Tools[0].Function.Parameters)
	}
	choiceMap, ok := chat.ToolChoice.(map[string]any)
	if !ok || choiceMap["type"] != "function" {
		t.Fatalf("tool_choice: %+v", chat.ToolChoice)
	}
	if len(chat.Messages) != 3 || chat.Messages[1].Role != "assistant" ||
		len(chat.Messages[1].ToolCalls) != 1 || chat.Messages[1].ToolCalls[0].Function.Arguments != `{"input":"text('ok')"}` {
		t.Fatalf("custom_tool_call history: %+v", chat.Messages)
	}
	if chat.Messages[2].Role != "tool" || chat.Messages[2].ToolCallID != "call_1" || len(chat.Messages[2].ContentParts) != 2 {
		t.Fatalf("custom_tool_call_output history: %+v", chat.Messages[2])
	}

	reply := &ChatCompletionResponse{Choices: []ChatCompletionChoice{{Message: ChatMessage{
		ToolCalls: []ChatToolCall{{
			ID:       "call_2",
			Type:     "function",
			Function: ChatToolFunction{Name: "exec", Arguments: `{"input":"text('hello')"}`},
		}},
	}}}}
	response := ResponseObjectFromChat("resp_c", &request, reply)
	if len(response.Output) != 1 {
		t.Fatalf("output: %+v", response.Output)
	}
	item := response.Output[0]
	if item.Type != "custom_tool_call" || item.ID != "ctc_call_2" || item.CallID != "call_2" || item.Name != "exec" || item.Input != "text('hello')" {
		t.Fatalf("custom_tool_call item: %+v", item)
	}

	events := ResponseStreamEvents(response)
	var names []string
	for _, event := range events {
		names = append(names, event.Name)
	}
	want := []string{
		"response.created",
		"response.output_item.added",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done",
		"response.output_item.done",
		"response.completed",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("stream events: got %v want %v", names, want)
	}
	if events[2].Data["delta"] != "text('hello')" || events[3].Data["input"] != "text('hello')" {
		t.Fatalf("stream payloads: %+v %+v", events[2].Data, events[3].Data)
	}
}

func TestResponseRequestAdditionalToolsAndNamespaces(t *testing.T) {
	raw := `{
		"model": "codex/gpt-6-luna",
		"tools": [
			{"type": "function", "name": "run", "description": "top-level run", "parameters": {"type": "object"}}
		],
		"tool_choice": {"type": "custom", "namespace": "functions", "name": "exec"},
		"input": [
			{
				"type": "additional_tools",
				"id": "at_1",
				"role": "developer",
				"tools": [
					{
						"type": "namespace",
						"name": "functions",
						"tools": [
							{"type": "custom", "name": "exec", "description": "run js"},
							{"type": "function", "name": "run", "description": "namespaced run", "parameters": {"type": "object"}}
						]
					},
					{
						"type": "namespace",
						"name": "other",
						"tools": [
							{"type": "function", "name": "run", "description": "other run", "parameters": {"type": "object"}},
							{"type": "function", "name": "very_long_tool_name_exceeding_the_sixty_four_character_limit_for_chat_tools", "description": "long", "parameters": {"type": "object"}}
						]
					}
				]
			},
			{"type": "message", "role": "user", "content": "hi"},
			{"type": "custom_tool_call", "id": "ctc_1", "call_id": "call_1", "namespace": "functions", "name": "exec", "input": "text('ok')"},
			{"type": "custom_tool_call_output", "call_id": "call_1", "output": "ok"}
		]
	}`
	request := decodeResponseRequest(t, raw)
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 3 || chat.Messages[0].Role != "user" {
		t.Fatalf("additional_tools must not emit a chat message: %+v", chat.Messages)
	}
	if len(chat.Tools) != 5 {
		t.Fatalf("got %d tools, want 5: %+v", len(chat.Tools), chat.Tools)
	}
	if chat.Tools[0].Function.Name != "run" ||
		chat.Tools[1].Function.Name != "functions__exec" ||
		chat.Tools[2].Function.Name != "functions__run" ||
		chat.Tools[3].Function.Name != "other__run" {
		t.Fatalf("unexpected flattened tool names: %+v", chat.Tools)
	}
	longChatName := chat.Tools[4].Function.Name
	if len(longChatName) > maxChatToolNameLength {
		t.Fatalf("long tool name %q exceeds %d chars", longChatName, maxChatToolNameLength)
	}
	choiceMap, ok := chat.ToolChoice.(map[string]any)
	if !ok {
		t.Fatalf("unexpected tool_choice: %+v", chat.ToolChoice)
	}
	fnChoice, ok := choiceMap["function"].(map[string]any)
	if !ok || fnChoice["name"] != "functions__exec" {
		t.Fatalf("tool_choice did not resolve namespace: %+v", chat.ToolChoice)
	}
	if chat.Messages[1].ToolCalls[0].Function.Name != "functions__exec" {
		t.Fatalf("replayed custom_tool_call lost namespace encoding: %+v", chat.Messages[1].ToolCalls)
	}

	reply := &ChatCompletionResponse{Choices: []ChatCompletionChoice{{Message: ChatMessage{
		ToolCalls: []ChatToolCall{
			{ID: "call_2", Type: "function", Function: ChatToolFunction{Name: "functions__exec", Arguments: `{"input":"text(1)"}`}},
			{ID: "call_3", Type: "function", Function: ChatToolFunction{Name: "other__run", Arguments: `{}`}},
			{ID: "call_4", Type: "function", Function: ChatToolFunction{Name: longChatName, Arguments: `{}`}},
		},
	}}}}
	response := ResponseObjectFromChat("resp_ns", &request, reply)
	if len(response.Output) != 3 {
		t.Fatalf("got %d output items, want 3: %+v", len(response.Output), response.Output)
	}
	if response.Output[0].Type != "custom_tool_call" || response.Output[0].Namespace != "functions" || response.Output[0].Name != "exec" || response.Output[0].Input != "text(1)" {
		t.Fatalf("unexpected custom_tool_call egress: %+v", response.Output[0])
	}
	if response.Output[1].Type != "function_call" || response.Output[1].Namespace != "other" || response.Output[1].Name != "run" {
		t.Fatalf("unexpected function_call egress: %+v", response.Output[1])
	}
	if response.Output[2].Type != "function_call" || response.Output[2].Namespace != "other" || response.Output[2].Name != "very_long_tool_name_exceeding_the_sixty_four_character_limit_for_chat_tools" {
		t.Fatalf("unexpected truncated tool egress: %+v", response.Output[2])
	}
	events := ResponseStreamEvents(response)
	if events[1].Data["item"].(ResponseOutputItem).Namespace != "functions" {
		t.Fatalf("SSE output_item.added missing namespace: %+v", events[1].Data)
	}
}

func TestResponseRequestAdditionalToolsWithoutMessagesRejected(t *testing.T) {
	raw := `{
		"model": "codex/gpt-6-luna",
		"input": [{"type": "additional_tools", "role": "developer", "tools": [{"type": "function", "name": "x"}]}]
	}`
	request := decodeResponseRequest(t, raw)
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 0 || len(chat.Tools) != 1 {
		t.Fatalf("expected 0 messages and 1 tool, got messages=%d tools=%d", len(chat.Messages), len(chat.Tools))
	}
}
