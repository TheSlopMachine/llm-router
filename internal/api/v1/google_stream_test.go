package v1

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestGoogleStreamWriter_SSEThinkingTextAndBufferedTools(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "google/gemini-2.5-pro", true, false)

	chunks := []string{
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"step 1 "}}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{"content":"Let me check."}}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""},"extra_content":{"google":{"thought_signature":"sig-stream"}}}]}}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"{\"city\":"}}]}}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"\"Tokyo\"}"}}]}}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-pro","choices":[],"usage":{"prompt_tokens":14,"completion_tokens":8,"total_tokens":22,"completion_tokens_details":{"reasoning_tokens":3}}}`,
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte("data: " + chunk + "\n\n")); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if _, err := writer.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatalf("done: %v", err)
	}

	transcript := builder.String()
	if strings.Contains(transcript, "event:") || strings.Contains(transcript, "[DONE]") {
		t.Fatalf("SSE transcript must not contain event: or [DONE]:\n%s", transcript)
	}

	lines := strings.Split(strings.TrimSpace(transcript), "\n\n")
	if len(lines) != 3 {
		t.Fatalf("frames = %d, want 3:\n%s", len(lines), transcript)
	}
	var finalFrame models.GoogleGenerateContentResponse
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[2], "data: ")), &finalFrame); err != nil {
		t.Fatalf("decode final frame: %v", err)
	}
	if finalFrame.Candidates[0].FinishReason != "STOP" {
		t.Fatalf("finishReason = %q, want STOP", finalFrame.Candidates[0].FinishReason)
	}
	if len(finalFrame.Candidates[0].Content.Parts) != 1 {
		t.Fatalf("final parts = %d, want 1", len(finalFrame.Candidates[0].Content.Parts))
	}
	part := finalFrame.Candidates[0].Content.Parts[0]
	if part.ThoughtSignature != "sig-stream" || part.FunctionCall == nil || part.FunctionCall.Args["city"] != "Tokyo" {
		t.Fatalf("tool call part = %+v", part)
	}
	if finalFrame.UsageMetadata == nil || finalFrame.UsageMetadata.TotalTokenCount != 22 || finalFrame.UsageMetadata.ThoughtsTokenCount != 3 {
		t.Fatalf("usageMetadata = %+v", finalFrame.UsageMetadata)
	}
}

func TestGoogleStreamWriter_JSONArrayAndInternalWrapper(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "google/gemini-2.5-flash", false, true)
	chunk := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":"stop"}]}`
	if _, err := writer.Write([]byte("data: " + chunk + "\n\n" + "data: [DONE]\n\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	var wrapped []models.GoogleInternalResponse
	if err := json.Unmarshal([]byte(builder.String()), &wrapped); err != nil {
		t.Fatalf("json array decode: %v\nbody:\n%s", err, builder.String())
	}
	if len(wrapped) != 2 || wrapped[0].Response == nil || wrapped[0].Response.Candidates[0].Content.Parts[0].Text != "Hi" {
		t.Fatalf("unexpected wrapped chunks: %+v", wrapped)
	}
	if wrapped[1].Response == nil || wrapped[1].Response.Candidates[0].FinishReason != "STOP" {
		t.Fatalf("unexpected final wrapped chunk: %+v", wrapped[1])
	}
}

func TestGoogleStreamWriter_TranslatesCRLFAndTrailingFrames(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "mock/m", true, false)
	chunk := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"mock/m","choices":[{"index":0,"delta":{"content":"hi"}}]}`
	if _, err := writer.Write([]byte("data: " + chunk + "\r\n\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if !strings.Contains(builder.String(), `"text":"hi"`) {
		t.Fatalf("CRLF frame must translate before the stream ends: %q", builder.String())
	}
	// A frame without its closing empty line is translated at the end.
	if _, err := writer.Write([]byte("data: " + strings.Replace(chunk, `"hi"`, `"there"`, 1) + "\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if !strings.Contains(builder.String(), `"text":"there"`) {
		t.Fatalf("trailing frame must translate on finish: %q", builder.String())
	}
}

func TestGoogleStreamWriter_MidStreamError(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "google/gemini-2.5-flash", true, false)
	writer.writeStreamError(errors.New("upstream broke"))
	if !strings.Contains(builder.String(), `"status":"INTERNAL"`) || !strings.Contains(builder.String(), `"upstream broke"`) {
		t.Fatalf("unexpected stream error frame: %s", builder.String())
	}
}

func TestGoogleStreamWriter_IgnoresOutOfBoundsToolIndex(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "google/gemini-2.5-flash", true, false)
	for _, chunk := range []string{
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":-1,"id":"call_neg","type":"function","function":{"name":"bad","arguments":"{}"}}]}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":1000000,"id":"call_big","type":"function","function":{"name":"bad","arguments":"{}"}}]}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"content":"ok"}}]}`,
	} {
		if _, err := writer.Write([]byte("data: " + chunk + "\n\n")); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if len(writer.pendingTools) > maxGooglePendingTools {
		t.Fatalf("pendingTools grew to %d, want <= %d", len(writer.pendingTools), maxGooglePendingTools)
	}
	if !strings.Contains(builder.String(), `"text":"ok"`) {
		t.Fatalf("valid text chunk missing: %s", builder.String())
	}
}

func TestGoogleStreamWriter_RejectsOversizedToolArguments(t *testing.T) {
	var builder strings.Builder
	writer := newGoogleStreamWriter(&builder, nil, "google/gemini-2.5-flash", true, false)
	start := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"big","arguments":""}}]}}]}`
	if _, err := writer.Write([]byte("data: " + start + "\n\n")); err != nil {
		t.Fatalf("start: %v", err)
	}
	writer.pendingTools[0].arguments.WriteString(strings.Repeat("a", maxGoogleToolArgumentBytes))
	overflow := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"google/gemini-2.5-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"x"}}]}}]}`
	if _, err := writer.Write([]byte("data: " + overflow + "\n\n")); err == nil {
		t.Fatal("oversized tool arguments were accepted")
	}
}
