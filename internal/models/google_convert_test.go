package models

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGoogleToChat_BasicAndSystemInstruction(t *testing.T) {
	raw := `{
		"systemInstruction": {"parts": [{"text": "Be concise."}, {"text": "Use metric."}]},
		"contents": [
			{"role": "user", "parts": [{"text": "Hello"}]},
			{"role": "model", "parts": [{"thought": true, "text": "thinking"}, {"text": "Hi!"}]},
			{"role": "user", "parts": [{"text": "How warm is it?"}]}
		],
		"generationConfig": {
			"maxOutputTokens": 512,
			"temperature": 0.4,
			"topP": 0.9,
			"stopSequences": ["STOP"],
			"candidateCount": 2,
			"seed": 42,
			"presencePenalty": 0.1,
			"frequencyPenalty": 0.2,
			"thinkingConfig": {"thinkingLevel": "HIGH", "thinkingBudget": 2048}
		}
	}`
	var request GoogleGenerateContentRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	chat, err := request.ToChat("google/gemini-2.5-flash", false)
	if err != nil {
		t.Fatal(err)
	}
	if chat.Model != "google/gemini-2.5-flash" ||
		chat.MaxTokens == nil || *chat.MaxTokens != 512 ||
		chat.Temperature == nil || *chat.Temperature != 0.4 ||
		chat.TopP == nil || *chat.TopP != 0.9 {
		t.Fatalf("unexpected scalars: %+v", chat)
	}
	if chat.N == nil || *chat.N != 2 || chat.Seed == nil || *chat.Seed != 42 {
		t.Fatalf("unexpected n/seed: %+v", chat)
	}
	if chat.ReasoningEffort == nil || *chat.ReasoningEffort != "high" {
		t.Fatalf("reasoning_effort: %+v", chat.ReasoningEffort)
	}
	if chat.Reasoning != nil || chat.MaxCompletionTokens != nil {
		t.Fatalf("thinkingBudget must stay unmapped: reasoning=%+v max_completion_tokens=%+v", chat.Reasoning, chat.MaxCompletionTokens)
	}
	if len(chat.Messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(chat.Messages))
	}
	if chat.Messages[0].Role != "system" || chat.Messages[0].Content != "Be concise.\nUse metric." {
		t.Fatalf("system: %+v", chat.Messages[0])
	}
	if chat.Messages[2].Role != "assistant" || chat.Messages[2].ReasoningContent != "thinking" || chat.Messages[2].Content != "Hi!" {
		t.Fatalf("assistant: %+v", chat.Messages[2])
	}
}

func TestGoogleToChat_ToolCallsWithSyntheticFIFOIDsAndSignature(t *testing.T) {
	raw := `{
		"contents": [
			{"role": "user", "parts": [{"text": "Weather in Paris and Berlin?"}]},
			{"role": "model", "parts": [
				{"thoughtSignature": "sig-1", "functionCall": {"name": "get_weather", "args": {"city": "Paris"}}},
				{"functionCall": {"name": "get_weather", "args": {"city": "Berlin"}}},
				{"functionCall": {"id": "explicit_3", "name": "get_time", "args": {"city": "Paris"}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "get_weather", "response": {"temp": 22}}},
				{"functionResponse": {"name": "get_weather", "response": {"temp": 18}}},
				{"functionResponse": {"id": "explicit_3", "name": "get_time", "response": {"time": "12:00"}}}
			]}
		],
		"tools": [{
			"functionDeclarations": [{
				"name": "get_weather",
				"description": "Lookup weather",
				"parameters": {
					"type": "OBJECT",
					"properties": {
						"city": {"type": "STRING"},
						"days": {"type": "INTEGER"}
					},
					"required": ["city"]
				}
			}]
		}],
		"toolConfig": {
			"functionCallingConfig": {
				"mode": "ANY",
				"allowedFunctionNames": ["get_weather"]
			}
		}
	}`
	var request GoogleGenerateContentRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	chat, err := request.ToChat("google/gemini-2.5-pro", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 5 {
		t.Fatalf("messages = %d, want 5", len(chat.Messages))
	}
	assistant := chat.Messages[1]
	if len(assistant.ToolCalls) != 3 {
		t.Fatalf("tool calls = %d, want 3", len(assistant.ToolCalls))
	}
	if assistant.ToolCalls[0].ID != "call_1" || assistant.ToolCalls[1].ID != "call_2" || assistant.ToolCalls[2].ID != "explicit_3" {
		t.Fatalf("unexpected tool call IDs: %+v", assistant.ToolCalls)
	}
	if got := ExtractGoogleThoughtSignature(assistant.ToolCalls[0].ExtraContent); got != "sig-1" {
		t.Fatalf("thoughtSignature = %q, want sig-1", got)
	}
	if chat.Messages[2].Role != "tool" || chat.Messages[2].ToolCallID != "call_1" {
		t.Fatalf("tool response 1: %+v", chat.Messages[2])
	}
	if chat.Messages[3].Role != "tool" || chat.Messages[3].ToolCallID != "call_2" {
		t.Fatalf("tool response 2: %+v", chat.Messages[3])
	}
	if chat.Messages[4].Role != "tool" || chat.Messages[4].ToolCallID != "explicit_3" {
		t.Fatalf("tool response 3: %+v", chat.Messages[4])
	}
	params := chat.Tools[0].Function.Parameters
	if params["type"] != "object" {
		t.Fatalf("schema type = %v, want object", params["type"])
	}
	properties := params["properties"].(map[string]any)
	if properties["city"].(map[string]any)["type"] != "string" {
		t.Fatalf("city type = %v, want string", properties["city"])
	}
	choiceMap, ok := chat.ToolChoice.(map[string]any)
	if !ok || choiceMap["type"] != "function" {
		t.Fatalf("tool_choice = %+v", chat.ToolChoice)
	}
}

func TestGoogleToChat_MultimodalAndResponseSchema(t *testing.T) {
	raw := `{
		"contents": [{
			"role": "user",
			"parts": [
				{"text": "Describe"},
				{"inlineData": {"mimeType": "image/png", "data": "iVBOR"}},
				{"inlineData": {"mimeType": "audio/wav", "data": "UklGR"}},
				{"inlineData": {"mimeType": "application/pdf", "data": "JVBER"}},
				{"fileData": {"mimeType": "image/jpeg", "fileUri": "https://example.com/a.jpg"}}
			]
		}],
		"generationConfig": {
			"responseMimeType": "application/json",
			"responseSchema": {"type": "OBJECT", "properties": {"summary": {"type": "STRING"}}}
		}
	}`
	var request GoogleGenerateContentRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	chat, err := request.ToChat("google/gemini-2.5-flash", true)
	if err != nil {
		t.Fatal(err)
	}
	if !chat.Stream || chat.StreamOptions == nil || !chat.StreamOptions.IncludeUsage {
		t.Fatalf("stream options missing: %+v", chat.StreamOptions)
	}
	parts := chat.Messages[0].ContentParts
	if len(parts) != 5 {
		t.Fatalf("parts = %d, want 5", len(parts))
	}
	if parts[0].Type != "text" || parts[1].Type != "image_url" || parts[2].Type != "input_audio" || parts[3].Type != "file" || parts[4].Type != "image_url" {
		t.Fatalf("unexpected part types: %+v", parts)
	}
	if parts[2].InputAudio == nil || parts[2].InputAudio.Format != "wav" {
		t.Fatalf("audio part: %+v", parts[2])
	}
	responseFormat, ok := chat.ResponseFormat.(map[string]any)
	if !ok || responseFormat["type"] != "json_schema" {
		t.Fatalf("response_format = %+v", chat.ResponseFormat)
	}
}

func TestGoogleToChat_FunctionResponseAttachments(t *testing.T) {
	raw := `{
		"contents": [
			{"role": "model", "parts": [{"functionCall": {"id": "call_1", "name": "read_file", "args": {}}}]},
			{"role": "user", "parts": [{"functionResponse": {
				"id": "call_1",
				"name": "read_file",
				"response": {"status": "ok"},
				"parts": [
					{"inlineData": {"mimeType": "image/png", "data": "iVBOR"}}
				]
			}}]}
		]
	}`
	var request GoogleGenerateContentRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	chat, err := request.ToChat("google/gemini-2.5-flash", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 2 || chat.Messages[1].Role != "tool" || chat.Messages[1].ToolCallID != "call_1" {
		t.Fatalf("tool message: %+v", chat.Messages)
	}
	parts := chat.Messages[1].ContentParts
	if len(parts) != 2 || parts[0].Text != `{"status": "ok"}` ||
		parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,iVBOR" {
		t.Fatalf("parts: %+v", parts)
	}
}

func TestGoogleToChat_FailClosedUnsupportedFeatures(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "cachedContent",
			raw:  `{"cachedContent":"cachedContents/123","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			want: "cachedContent",
		},
		{
			name: "googleSearch tool",
			raw:  `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}}]}`,
			want: "googleSearch",
		},
		{
			name: "codeExecution tool",
			raw:  `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"codeExecution":{}}]}`,
			want: "codeExecution",
		},
		{
			name: "urlContext tool",
			raw:  `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"urlContext":{}}]}`,
			want: "urlContext",
		},
		{
			name: "gs fileUri",
			raw:  `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://bucket/doc.pdf"}}]}]}`,
			want: "not supported",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var request GoogleGenerateContentRequest
			if err := json.Unmarshal([]byte(testCase.raw), &request); err != nil {
				t.Fatal(err)
			}
			_, err := request.ToChat("google/gemini-2.5-flash", false)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("got err=%v, want substring %q", err, testCase.want)
			}
		})
	}
}

func TestGoogleGenerateContentResponseFromChat(t *testing.T) {
	chatResponse := &ChatCompletionResponse{
		ID:    "chatcmpl-123",
		Model: "google/gemini-2.5-pro",
		Choices: []ChatCompletionChoice{
			{
				Index:        0,
				FinishReason: "tool_calls",
				Message: ChatMessage{
					Role:             "assistant",
					ReasoningContent: "need weather",
					Content:          "Checking",
					ToolCalls: []ChatToolCall{
						{
							ID:   "call_1",
							Type: "function",
							Function: ChatToolFunction{
								Name:      "get_weather",
								Arguments: `{"city":"Paris"}`,
							},
							ExtraContent: map[string]any{
								"google": map[string]any{"thought_signature": "sig-xyz"},
							},
						},
					},
				},
			},
		},
		Usage: ChatCompletionUsage{
			PromptTokens:            10,
			CompletionTokens:        5,
			TotalTokens:             15,
			PromptTokensDetails:     &PromptTokensDetails{CachedTokens: 4},
			CompletionTokensDetails: &CompletionTokensDetails{ReasoningTokens: 2},
		},
	}

	converted := GoogleGenerateContentResponseFromChat(chatResponse, "google/gemini-2.5-pro")
	if converted.ResponseID != "chatcmpl-123" || converted.ModelVersion != "google/gemini-2.5-pro" {
		t.Fatalf("envelope metadata: %+v", converted)
	}
	if len(converted.Candidates) != 1 || converted.Candidates[0].FinishReason != "STOP" {
		t.Fatalf("candidates: %+v", converted.Candidates)
	}
	parts := converted.Candidates[0].Content.Parts
	if len(parts) != 3 {
		t.Fatalf("parts = %d, want 3", len(parts))
	}
	if !parts[0].Thought || parts[0].Text != "need weather" || parts[1].Text != "Checking" {
		t.Fatalf("text/thought parts: %+v", parts)
	}
	if parts[2].ThoughtSignature != "sig-xyz" || parts[2].FunctionCall == nil || parts[2].FunctionCall.Args["city"] != "Paris" {
		t.Fatalf("function call part: %+v", parts[2])
	}
	if converted.UsageMetadata == nil || converted.UsageMetadata.ThoughtsTokenCount != 2 || converted.UsageMetadata.CachedContentTokenCount != 4 {
		t.Fatalf("usage metadata: %+v", converted.UsageMetadata)
	}
}

func TestGoogleToChat_FunctionResponseInModelContent(t *testing.T) {
	raw := `{
		"contents": [
			{"role": "user", "parts": [{"text": "List files"}]},
			{"role": "model", "parts": [
				{"functionCall": {"id": "call_abc", "name": "list_dir", "args": {"path": "."}}}
			]},
			{"role": "model", "parts": [
				{"functionResponse": {"id": "call_abc", "name": "list_dir", "response": {"files": ["README.md"]}}}
			]}
		]
	}`
	var request GoogleGenerateContentRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	chat, err := request.ToChat("kiro/claude-haiku-4.5", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 3 {
		t.Fatalf("messages = %d, want 3: %+v", len(chat.Messages), chat.Messages)
	}
	if chat.Messages[2].Role != "tool" || chat.Messages[2].ToolCallID != "call_abc" || chat.Messages[2].Name != "list_dir" {
		t.Fatalf("tool message = %+v", chat.Messages[2])
	}
}
