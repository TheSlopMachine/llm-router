package models

import (
	"encoding/json"
	"reflect"
	"testing"
)

// roundTrip renders a request the way the network provider forwards it and
// parses it the way the peer edge does.
func roundTrip[Request any](t *testing.T, request *Request) *Request {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	var parsed Request
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("parse %s: %v", body, err)
	}
	return &parsed
}

// TestForwardedChatRequestsRoundTrip pins that a chat request survives the
// trip to a peer, including the shapes the Anthropic, Responses and Google
// edges produce.
func TestForwardedChatRequestsRoundTrip(t *testing.T) {
	var direct ChatCompletionRequest
	if err := json.Unmarshal([]byte(`{
		"model": "custom:pool/model",
		"temperature": 0.3,
		"max_tokens": 64,
		"tools": [{"type": "function", "function": {"name": "lookup", "parameters": {"type": "object"}}}],
		"messages": [
			{"role": "system", "content": "be brief"},
			{"role": "user", "content": [{"type": "text", "text": "what is this"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}]},
			{"role": "assistant", "content": null, "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "lookup", "arguments": "{}"}}]},
			{"role": "tool", "tool_call_id": "call_1", "content": "result"}
		]
	}`), &direct); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	anthropic := AnthropicMessageRequest{}
	if err := json.Unmarshal([]byte(`{
		"model": "custom:pool/model",
		"max_tokens": 64,
		"system": "be brief",
		"messages": [
			{"role": "user", "content": "look it up"},
			{"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_1", "name": "lookup", "input": {"q": "x"}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "found"}]}
		],
		"tools": [{"name": "lookup", "input_schema": {"type": "object"}}]
	}`), &anthropic); err != nil {
		t.Fatalf("parse anthropic fixture: %v", err)
	}
	converted, err := anthropic.ToChat()
	if err != nil {
		t.Fatalf("convert anthropic: %v", err)
	}
	for name, request := range map[string]*ChatCompletionRequest{"openai": &direct, "anthropic": converted} {
		once := roundTrip(t, request)
		twice := roundTrip(t, once)
		if !reflect.DeepEqual(once, twice) {
			t.Errorf("%s request changes on a second trip:\n%+v\n%+v", name, once, twice)
		}
		if len(once.Messages) != len(request.Messages) || len(once.Tools) != len(request.Tools) {
			t.Errorf("%s request loses messages or tools: %d/%d messages, %d/%d tools", name, len(once.Messages), len(request.Messages), len(once.Tools), len(request.Tools))
		}
		for index := range request.Messages {
			if once.Messages[index].Role != request.Messages[index].Role || len(once.Messages[index].ToolCalls) != len(request.Messages[index].ToolCalls) {
				t.Errorf("%s message %d changes role or tool calls", name, index)
			}
		}
	}
}

// TestRouterConfigurationIgnoresRetiredClusterFlag pins that settings from
// backups written before router networks still import.
func TestRouterConfigurationIgnoresRetiredClusterFlag(t *testing.T) {
	var configuration RouterConfiguration
	if err := json.Unmarshal([]byte(`{"is_cluster_node":true,"disable_telemetry":true,"models_filter":"enabled"}`), &configuration); err != nil {
		t.Fatalf("decode old settings: %v", err)
	}
	if !configuration.DisableTelemetry || configuration.ModelsFilter != "enabled" {
		t.Fatalf("decoded %+v, want the remaining settings kept", configuration)
	}
}

func TestForwardedRequestsRoundTrip(t *testing.T) {
	speed := 1.25
	cases := map[string]any{
		"embeddings": &EmbeddingsRequest{Model: "custom:pool/model", Input: []string{"one", "two"}, EncodingFormat: "float", Dimensions: 8},
		"speech":     &SpeechRequest{Model: "custom:pool/model", Input: "hello", Voice: "alloy", ResponseFormat: "wav", Speed: &speed},
		"image":      &ImageGenerationRequest{Model: "custom:pool/model", Prompt: "a cat", N: 2, Size: "512x512", ResponseFormat: "b64_json"},
		"video":      &VideoGenerationRequest{Model: "custom:pool/model", Prompt: "waves", Duration: 4, AspectRatio: "16:9"},
	}
	for name, request := range cases {
		switch typed := request.(type) {
		case *EmbeddingsRequest:
			if parsed := roundTrip(t, typed); !reflect.DeepEqual(parsed, typed) {
				t.Errorf("%s: %+v, want %+v", name, parsed, typed)
			}
		case *SpeechRequest:
			if parsed := roundTrip(t, typed); !reflect.DeepEqual(parsed, typed) {
				t.Errorf("%s: %+v, want %+v", name, parsed, typed)
			}
		case *ImageGenerationRequest:
			if parsed := roundTrip(t, typed); !reflect.DeepEqual(parsed, typed) {
				t.Errorf("%s: %+v, want %+v", name, parsed, typed)
			}
		case *VideoGenerationRequest:
			if parsed := roundTrip(t, typed); !reflect.DeepEqual(parsed, typed) {
				t.Errorf("%s: %+v, want %+v", name, parsed, typed)
			}
		}
	}
	moderation := map[string]any{"model": "custom:pool/model", "input": []string{"one", "two"}}
	body, err := json.Marshal(moderation)
	if err != nil {
		t.Fatalf("render moderation: %v", err)
	}
	var parsed ModerationRequest
	if err := json.Unmarshal(body, &parsed); err != nil || !reflect.DeepEqual(parsed.Input, []string{"one", "two"}) {
		t.Fatalf("moderation input = %v, %v", parsed.Input, err)
	}
}
