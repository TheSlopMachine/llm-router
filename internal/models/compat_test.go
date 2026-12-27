package models

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCompletionRequest_PromptShapes(t *testing.T) {
	var single CompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","prompt":"hi"}`), &single); err != nil {
		t.Fatalf("string prompt: %v", err)
	}
	if len(single.Prompt) != 1 || single.Prompt[0] != "hi" {
		t.Fatalf("prompt: %+v", single.Prompt)
	}
	var list CompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","prompt":["a","b"]}`), &list); err != nil {
		t.Fatalf("list prompt: %v", err)
	}
	if len(list.Prompt) != 2 {
		t.Fatalf("prompt: %+v", list.Prompt)
	}
	var tokens CompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","prompt":[1,2,3]}`), &tokens); err == nil {
		t.Fatal("token-id prompt must be refused")
	}
	var missing CompletionRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m"}`), &missing); err == nil {
		t.Fatal("missing prompt must be refused")
	}
}

func TestCompletionRequest_ToChat(t *testing.T) {
	seed := int64(7)
	request := CompletionRequest{
		Model:   "mock/m",
		Prompt:  []string{"hello"},
		Suffix:  " world",
		System:  "sys",
		Seed:    &seed,
		Images:  []string{"https://x/y.png"},
		Options: map[string]any{"temperature": 0.5, "num_predict": float64(32)},
	}
	request.NormalizeAliases()
	chat := request.ToChat()
	if len(chat.Messages) != 2 {
		t.Fatalf("messages: %d", len(chat.Messages))
	}
	if chat.Messages[0].Role != "system" || chat.Messages[0].Content != "sys" {
		t.Fatalf("system: %+v", chat.Messages[0])
	}
	user := chat.Messages[1]
	if !strings.Contains(user.Content, "hello world") {
		t.Fatalf("prompt+suffix: %q", user.Content)
	}
	if len(user.ContentParts) != 2 {
		t.Fatalf("parts: %+v", user.ContentParts)
	}
	if chat.MaxTokens == nil || *chat.MaxTokens != 32 || chat.Temperature == nil || *chat.Temperature != 0.5 {
		t.Fatalf("options: %+v", chat)
	}
}

func TestModerationRequest_Shapes(t *testing.T) {
	var single ModerationRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","input":"bad"}`), &single); err != nil {
		t.Fatalf("string: %v", err)
	}
	var list ModerationRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","input":["a","b"]}`), &list); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Input) != 2 {
		t.Fatalf("input: %+v", list.Input)
	}
	var parts ModerationRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","input":[{"text":"x"},{"content":"y"}]}`), &parts); err != nil {
		t.Fatalf("parts: %v", err)
	}
	if len(parts.Input) != 2 || parts.Input[1] != "y" {
		t.Fatalf("input: %+v", parts.Input)
	}
	var missing ModerationRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m"}`), &missing); err == nil {
		t.Fatal("missing input must be refused")
	}
}

func TestChatCompletionRequest_NormalizeAliases(t *testing.T) {
	var request ChatCompletionRequest
	raw := `{"model":"mock/m","messages":[],"random_seed":42,"reasoning":{"effort":"high","max_tokens":500},"format":{"type":"json_object"},"options":{"temperature":0.3,"top_p":0.9,"seed":11,"stop":["x"],"num_predict":64}}`
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	request.NormalizeAliases()
	if request.Seed == nil || *request.Seed != 42 {
		t.Fatalf("random_seed: %+v", request.Seed)
	}
	if request.ReasoningEffort == nil || *request.ReasoningEffort != "high" {
		t.Fatalf("reasoning effort: %+v", request.ReasoningEffort)
	}
	if request.MaxCompletionTokens == nil || *request.MaxCompletionTokens != 500 {
		t.Fatalf("reasoning max tokens: %+v", request.MaxCompletionTokens)
	}
	if request.ResponseFormat == nil {
		t.Fatal("format must map to response_format")
	}
	if request.Temperature == nil || *request.Temperature != 0.3 || request.TopP == nil || *request.TopP != 0.9 {
		t.Fatalf("options: %+v", request)
	}
	if request.MaxTokens == nil || *request.MaxTokens != 64 {
		t.Fatalf("num_predict: %v", request.MaxTokens)
	}
}

func TestChatCompletionRequest_KeepsSentZeros(t *testing.T) {
	var request ChatCompletionRequest
	body := `{"model":"custom/model","messages":[{"role":"user","content":"hi"}],"max_tokens":0,"temperature":0,"top_p":0,"options":{"temperature":0.7,"top_p":0.9,"num_predict":64}}`
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	request.NormalizeAliases()
	encoded, err := json.Marshal(&request)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode the encoded request: %v", err)
	}
	for _, key := range []string{"max_tokens", "temperature", "top_p"} {
		if fields[key] != 0.0 {
			t.Errorf("%s: a sent zero became %v", key, fields[key])
		}
	}
}

func TestEmbeddingsRequest_NormalizeAliases(t *testing.T) {
	var request EmbeddingsRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","input":"hi","output_dimension":1536,"output_dtype":"float32"}`), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if request.Dimensions != 1536 {
		t.Fatalf("output_dimension: %d", request.Dimensions)
	}
	if len(request.Input) != 1 {
		t.Fatalf("input: %+v", request.Input)
	}
}

func TestResponseRequest_ToChat(t *testing.T) {
	raw := `{"model":"mock/m","instructions":"be nice","input":[{"type":"message","role":"user","content":"hi"}],"tools":[{"type":"function","name":"f","description":"d"}]}`
	var request ResponseRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("messages: %+v", chat.Messages)
	}
	if chat.Messages[0].Role != "system" || len(chat.Tools) != 1 {
		t.Fatalf("chat: %+v", chat)
	}
	var strReq ResponseRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","input":"hello"}`), &strReq); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if texts := strReq.InputTexts(); len(texts) != 1 || texts[0] != "hello" {
		t.Fatalf("texts: %+v", texts)
	}
}

func TestThreadMessageRequest_Texts(t *testing.T) {
	var request ThreadMessageRequest
	if err := json.Unmarshal([]byte(`{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if texts := request.ThreadMessageTexts(); len(texts) != 2 {
		t.Fatalf("texts: %+v", texts)
	}
}

func TestAnthropicCompleteRequest_ToMessageRequest(t *testing.T) {
	request := AnthropicCompleteRequest{Model: "mock/m", Prompt: "hi", MaxTokensToSample: 16}
	msg := request.ToMessageRequest()
	if msg.Model != "mock/m" || msg.MaxTokens != 16 || len(msg.Messages) != 1 {
		t.Fatalf("message request: %+v", msg)
	}
	chat, err := msg.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 1 || chat.Messages[0].Content != "hi" {
		t.Fatalf("chat: %+v", chat.Messages)
	}
}

func TestChatMessage_FileParts(t *testing.T) {
	raw := `{"role":"user","content":[
		{"type":"text","text":"compare"},
		{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,JVBE"}},
		{"type":"file","file":{"filename":"b.txt","file_data":"data:text/plain;base64,aGk="}}
	]}`
	var message ChatMessage
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(message.ContentParts) != 3 || message.ContentParts[1].File == nil || message.ContentParts[2].File.Filename != "b.txt" {
		t.Fatalf("parts: %+v", message.ContentParts)
	}
	request := ChatCompletionRequest{Messages: []ChatMessage{message}}
	if got := request.InputModalities(); len(got) != 1 || got[0] != "file" {
		t.Fatalf("InputModalities: got %v, want [file]", got)
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.Contains(string(encoded), `"file":{"file_data":"data:application/pdf;base64,JVBE","filename":"a.pdf"}`) {
		t.Fatalf("encoded: %s", encoded)
	}
	for name, part := range map[string]string{
		"file_id":      `{"type":"file","file":{"file_id":"file-1"}}`,
		"plain base64": `{"type":"file","file":{"file_data":"JVBE"}}`,
		"no body":      `{"type":"file"}`,
	} {
		var bad ChatMessage
		err := json.Unmarshal([]byte(`{"role":"user","content":[`+part+`]}`), &bad)
		if !errors.Is(err, ErrInvalidAttachment) {
			t.Fatalf("%s: got %v, want ErrInvalidAttachment", name, err)
		}
	}
}

func TestAnthropicMessageRequest_Documents(t *testing.T) {
	raw := `{"model":"mock/m","max_tokens":16,"messages":[{"role":"user","content":[
		{"type":"document","title":"a.pdf","source":{"type":"base64","media_type":"application/pdf","data":"JVBE"}},
		{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hi"}},
		{"type":"text","text":"compare them"}
	]}]}`
	var request AnthropicMessageRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	parts := chat.Messages[0].ContentParts
	if len(parts) != 3 || parts[0].File == nil || parts[0].File.Filename != "a.pdf" ||
		parts[1].File == nil || parts[1].File.FileData != "data:text/plain;base64,aGk=" || parts[2].Text != "compare them" {
		t.Fatalf("parts: %+v", parts)
	}
	var remote AnthropicMessageRequest
	if err := json.Unmarshal([]byte(`{"model":"mock/m","max_tokens":16,"messages":[{"role":"user","content":[
		{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]}]}`), &remote); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, err := remote.ToChat(); !errors.Is(err, ErrInvalidAttachment) {
		t.Fatalf("url document: got %v, want ErrInvalidAttachment", err)
	}
}

func TestAnthropicMessageRequest_ToolResultAttachments(t *testing.T) {
	raw := `{"model":"mock/m","max_tokens":16,"messages":[
		{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"read_file","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":[
			{"type":"text","text":"play.png"},
			{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}},
			{"type":"document","title":"a.pdf","source":{"type":"base64","media_type":"application/pdf","data":"JVBE"}}
		]}]}
	]}`
	var request AnthropicMessageRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 2 || chat.Messages[1].Role != "tool" || chat.Messages[1].ToolCallID != "call_1" {
		t.Fatalf("tool message: %+v", chat.Messages)
	}
	parts := chat.Messages[1].ContentParts
	if len(parts) != 3 || parts[0].Text != "play.png" ||
		parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,iVBO" ||
		parts[2].File == nil || parts[2].File.Filename != "a.pdf" {
		t.Fatalf("parts: %+v", parts)
	}
}

func TestAnthropicMessageRequest_SystemRoleMessage(t *testing.T) {
	raw := `{"model":"mock/m","max_tokens":16,"messages":[
		{"role":"user","content":"hello"},
		{"role":"system","content":[{"type":"text","text":"SessionStart hook output"}]}
	]}`
	var request AnthropicMessageRequest
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	chat, err := request.ToChat()
	if err != nil {
		t.Fatalf("to chat: %v", err)
	}
	if len(chat.Messages) != 2 || chat.Messages[1].Role != "system" || chat.Messages[1].Content != "SessionStart hook output" {
		t.Fatalf("messages: %+v", chat.Messages)
	}
}

func TestBatchRecord_InfoAndResults(t *testing.T) {
	record := &BatchRecord{ID: "batch_x", Entries: []BatchEntry{{CustomID: "a"}, {CustomID: "b"}}}
	record.Results = []BatchResultLine{
		{CustomID: "a", Result: json.RawMessage(`{"type":"succeeded","message":{}}`)},
		{CustomID: "b", Result: json.RawMessage(`{"type":"errored","error":{}}`)},
	}
	batch := record.ToBatchInfo("/results")
	if batch.RequestCounts.Succeeded != 1 || batch.RequestCounts.Errored != 1 || batch.RequestCounts.Processing != 0 {
		t.Fatalf("counts: %+v", batch.RequestCounts)
	}
	lines := record.BatchResults()
	if strings.Count(lines, "\n") != 2 || !strings.Contains(lines, `"custom_id":"a"`) {
		t.Fatalf("jsonl: %q", lines)
	}
}

func TestEstimateInputTokens(t *testing.T) {
	if got := EstimateInputTokens([]string{"abcd"}); got != 1 {
		t.Fatalf("got %d", got)
	}
	if got := EstimateInputTokens(nil); got != 1 {
		t.Fatalf("empty got %d", got)
	}
	if got := EstimateInputTokens([]string{strings.Repeat("a", 400)}); got != 100 {
		t.Fatalf("got %d", got)
	}
}

func TestChatInputTexts(t *testing.T) {
	chat := &ChatCompletionRequest{Messages: []ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "user", ContentParts: []ChatMessageContentPart{{Type: "text", Text: "there"}}},
	}}
	if texts := chat.InputTexts(); len(texts) != 2 {
		t.Fatalf("texts: %+v", texts)
	}
}

func TestIDPrefixes(t *testing.T) {
	for id, prefix := range map[string]string{
		NewResponseID(): "resp_", NewAssistantID(): "asst_", NewThreadID(): "thread_",
		NewThreadMessageID(): "msg_", NewRunID(): "run_",
		NewBatchID(): "batch_", NewConversationID(): "conv_",
		NewModerationID(): "modr_",
	} {
		if !strings.HasPrefix(id, prefix) {
			t.Fatalf("id %q missing prefix %q", id, prefix)
		}
	}
}
