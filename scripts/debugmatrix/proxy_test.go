package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseWireRequestsAllProtocols(t *testing.T) {
	// OpenAI Chat with inline system, tool-result image, and reasoning_effort.
	chat := wireExchange{Protocol: "openai-chat", Path: "/v1/chat/completions"}
	parseWireRequest(&chat, []byte(`{
		"model":"google/gemini-2.5-flash",
		"stream":true,
		"reasoning_effort":"xhigh",
		"tools":[{"type":"function","function":{"name":"read_file"}}],
		"messages":[
			{"role":"system","content":"lead"},
			{"role":"user","content":"hi"},
			{"role":"system","content":"inline"},
			{"role":"tool","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,abc"}}]}
		]
	}`))
	if chat.ToolCount != 1 || !chat.InlineSystem || chat.ToolResultImgs != 1 || chat.ReasoningSummary != "reasoning_effort=xhigh" {
		t.Fatalf("unexpected chat parse: %+v", chat)
	}

	// OpenAI Responses with freeform custom tool and output image.
	resp := wireExchange{Protocol: "openai-responses", Path: "/v1/responses"}
	parseWireRequest(&resp, []byte(`{
		"model":"codex/gpt-6-luna",
		"tools":[{"type":"custom","name":"apply_patch"},{"type":"function","name":"exec_command"}],
		"input":[
			{"role":"user","content":"hi"},
			{"type":"function_call_output","output":[{"type":"input_image","image_url":"data:image/png;base64,abc"}]}
		]
	}`))
	if resp.ToolCount != 2 || resp.CustomToolCount != 1 || resp.ToolResultImgs != 1 {
		t.Fatalf("unexpected responses parse: %+v", resp)
	}

	// Anthropic Messages with inline system role and tool_result image.
	anth := wireExchange{Protocol: "anthropic-messages", Path: "/v1/messages"}
	parseWireRequest(&anth, []byte(`{
		"model":"codex/gpt-6-luna",
		"tools":[{"name":"Read"}],
		"messages":[
			{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","data":"abc"}}]}]},
			{"role":"system","content":"mid-conversation"}
		]
	}`))
	if anth.ToolCount != 1 || !anth.InlineSystem || anth.ToolResultImgs != 1 {
		t.Fatalf("unexpected anthropic parse: %+v", anth)
	}

	// Gemini with functionResponse inlineData image.
	gem := wireExchange{Protocol: "gemini", Path: "/v1beta/models/google/gemini-3.6-flash:streamGenerateContent"}
	parseWireRequest(&gem, []byte(`{
		"tools":[{"functionDeclarations":[{"name":"read_file"}]}],
		"contents":[{"role":"user","parts":[{"functionResponse":{"name":"read_file","parts":[{"inlineData":{"mimeType":"image/png","data":"abc"}}]}}]}]
	}`))
	if gem.Model != "google/gemini-3.6-flash" || !gem.Stream || gem.ToolCount != 1 || gem.ToolResultImgs != 1 {
		t.Fatalf("unexpected gemini parse: %+v", gem)
	}
}

func TestParseSSEResponsesAndCaptureProxy(t *testing.T) {
	chatSSE := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"/work/blind.png\"}"}}]}}]}`,
		`data: {"choices":[{"index":0,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5}}`,
		`data: [DONE]`,
	}, "\n")
	ex := wireExchange{Protocol: "openai-chat", ContentType: "text/event-stream", StatusCode: 200}
	parseWireResponse(&ex, []byte(chatSSE))
	if !ex.StreamComplete || ex.FinishReason != "tool_calls" || len(ex.EmittedTools) != 1 || ex.EmittedTools[0].Name != "read_file" || !ex.HasUsage || ex.InputTokens != 12 {
		t.Fatalf("unexpected SSE parse: %+v", ex)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	proxy, err := startCaptureProxy(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	proxy.SetPhase("core")

	resp, err := http.Post("http://"+proxy.Address()+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"m","api_key":"secret-value"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	proxy.WaitIdle(2 * time.Second)
	snapshot := proxy.Snapshot()
	if len(snapshot) != 1 {
		t.Fatalf("got %d exchanges, want 1", len(snapshot))
	}
	if snapshot[0].Phase != "core" || !snapshot[0].HasUsage || snapshot[0].InputTokens != 3 {
		t.Fatalf("unexpected captured exchange: %+v", snapshot[0])
	}
	if strings.Contains(snapshot[0].RequestExcerpt, "secret-value") {
		t.Fatalf("expected api_key redaction, got %s", snapshot[0].RequestExcerpt)
	}
}
