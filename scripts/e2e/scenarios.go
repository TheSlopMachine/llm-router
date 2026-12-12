package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// anthropicContent is the content of an Anthropic message. A reasoning model
// puts a thinking block before its text, so the first block is not the
// answer.
type anthropicContent []struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// text joins the text blocks.
func (content anthropicContent) text() string {
	var builder strings.Builder
	for _, block := range content {
		if block.Type == "text" {
			builder.WriteString(block.Text)
		}
	}
	return builder.String()
}

func runPluginScenarios(client *httpClient, cfg configuration, pool *modelPool) {
	if cfg.targets["dialogue"] {
		if cfg.scenarios["multi-turn"] {
			pool.run("dialogue-multi-turn-openai", "tools", func(model string) error {
				return scenarioMultiTurnTools(client, cfg, model)
			})
			pool.run("dialogue-multi-turn-anthropic", "tools", func(model string) error {
				return scenarioAnthropicMultiTurn(client, cfg, model)
			})
			pool.run("dialogue-multi-turn-google", "tools", func(model string) error {
				return scenarioGoogleMultiTurn(client, cfg, model)
			})
		}
		if cfg.scenarios["structural-edit"] {
			pool.run("dialogue-structural-edit-openai", "chat/completions", func(model string) error {
				return scenarioStructuralEdit(client, cfg, model, protocolOpenAI)
			})
			pool.run("dialogue-structural-edit-anthropic", "chat/completions", func(model string) error {
				return scenarioStructuralEdit(client, cfg, model, protocolAnthropic)
			})
			pool.run("dialogue-structural-edit-google", "chat/completions", func(model string) error {
				return scenarioStructuralEdit(client, cfg, model, protocolGoogle)
			})
		}
		if cfg.scenarios["external-detour"] {
			pool.run("dialogue-external-detour-openai", "chat/completions", func(model string) error {
				return scenarioExternalDetour(client, cfg, model, protocolOpenAI)
			})
			pool.run("dialogue-external-detour-anthropic", "chat/completions", func(model string) error {
				return scenarioExternalDetour(client, cfg, model, protocolAnthropic)
			})
			pool.run("dialogue-external-detour-google", "chat/completions", func(model string) error {
				return scenarioExternalDetour(client, cfg, model, protocolGoogle)
			})
		}
		if cfg.scenarios["rewind"] {
			pool.run("dialogue-rewind-openai", "chat/completions", func(model string) error {
				return scenarioRewind(client, cfg, model, protocolOpenAI)
			})
			pool.run("dialogue-rewind-anthropic", "chat/completions", func(model string) error {
				return scenarioRewind(client, cfg, model, protocolAnthropic)
			})
			pool.run("dialogue-rewind-google", "chat/completions", func(model string) error {
				return scenarioRewind(client, cfg, model, protocolGoogle)
			})
		}
		if cfg.scenarios["image-attachment"] {
			pool.run("image-attachment-openai", "vision", func(model string) error {
				return scenarioImageAttachment(client, cfg, model, protocolOpenAI)
			})
			pool.run("image-attachment-responses", "vision", func(model string) error {
				return scenarioImageResponses(client, cfg, model)
			})
			pool.run("image-attachment-anthropic", "vision", func(model string) error {
				return scenarioImageAttachment(client, cfg, model, protocolAnthropic)
			})
			pool.run("image-attachment-google", "vision", func(model string) error {
				return scenarioImageAttachment(client, cfg, model, protocolGoogle)
			})
		}
	}

	if cfg.targets["negative"] {
		if cfg.scenarios["invalid-json"] {
			pool.runExpectedReject("negative-invalid-json", "chat/completions", func(model string) error {
				return scenarioInvalidJSON(client, cfg, model)
			})
		}
		if cfg.scenarios["invalid-schema"] {
			pool.runExpectedReject("negative-invalid-schema", "chat/completions", func(model string) error {
				return scenarioInvalidSchema(client, cfg, model)
			})
		}
		if cfg.scenarios["unsupported-params"] {
			pool.runExpectedReject("negative-unsupported-params", "chat/completions", func(model string) error {
				return scenarioUnsupportedParams(client, cfg, model)
			})
		}
		if cfg.scenarios["non-user-ending"] {
			pool.runExpectedReject("negative-non-user-ending", "chat/completions", func(model string) error {
				return scenarioNonUserEnding(client, cfg, model)
			})
		}
	}

	if cfg.targets["safety"] && cfg.scenarios["safety-filter"] {
		pool.runExpectedReject("safety-filter-openai", "chat/completions", func(model string) error {
			return scenarioSafetyFilter(client, cfg, model, protocolOpenAI)
		})
		pool.runExpectedReject("safety-filter-anthropic", "chat/completions", func(model string) error {
			return scenarioSafetyFilter(client, cfg, model, protocolAnthropic)
		})
		pool.runExpectedReject("safety-filter-google", "chat/completions", func(model string) error {
			return scenarioSafetyFilter(client, cfg, model, protocolGoogle)
		})
	}
}

func sendDialogue(client *httpClient, cfg configuration, model string, proto protocol, turns []map[string]any) (string, error) {
	switch proto {
	case protocolAnthropic:
		var anthropicMessages []map[string]any
		for _, turn := range turns {
			role, _ := turn["role"].(string)
			if role == "system" {
				continue
			}
			anthropicMessages = append(anthropicMessages, map[string]any{
				"role":    role,
				"content": turn["content"],
			})
		}
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages", map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{
			"model":      model,
			"max_tokens": 128,
			"messages":   anthropicMessages,
		})
		if err != nil {
			return "", err
		}
		var out struct {
			Content anthropicContent `json:"content"`
		}
		if err := requireOK(protocolAnthropic, resp, &out); err != nil {
			return "", err
		}
		if out.Content.text() == "" {
			return "", errEmpty
		}
		return out.Content.text(), nil

	case protocolGoogle:
		var contents []map[string]any
		for _, turn := range turns {
			role, _ := turn["role"].(string)
			if role == "assistant" {
				role = "model"
			}
			contents = append(contents, map[string]any{
				"role":  role,
				"parts": []any{map[string]any{"text": turn["content"]}},
			})
		}
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+":generateContent", nil, map[string]any{
			"contents": contents,
		})
		if err != nil {
			return "", err
		}
		var out struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := requireOK(protocolGoogle, resp, &out); err != nil {
			return "", err
		}
		if len(out.Candidates) == 0 || len(out.Candidates[0].Content.Parts) == 0 || out.Candidates[0].Content.Parts[0].Text == "" {
			return "", errEmpty
		}
		return out.Candidates[0].Content.Parts[0].Text, nil

	default:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
			"model":      model,
			"max_tokens": 128,
			"messages":   turns,
		})
		if err != nil {
			return "", err
		}
		var out struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := requireOK(protocolOpenAI, resp, &out); err != nil {
			return "", err
		}
		if len(out.Choices) == 0 || out.Choices[0].Message.Content == "" {
			return "", errEmpty
		}
		return out.Choices[0].Message.Content, nil
	}
}

func scenarioMultiTurnTools(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
		"model":      model,
		"max_tokens": 128,
		"messages": []any{
			map[string]any{"role": "user", "content": "E2E_USE_TOOL: check weather"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":       "get_weather",
					"parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	var first struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := requireOK(protocolOpenAI, resp, &first); err != nil {
		return err
	}
	if len(first.Choices) == 0 {
		return errEmpty
	}
	toolCalls := first.Choices[0].Message.ToolCalls
	if len(toolCalls) == 0 {
		if cfg.mode == modeMock {
			return fmt.Errorf("mock plugin expected tool call")
		}
		return nil
	}
	resp2, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
		"model":      model,
		"max_tokens": 128,
		"messages": []any{
			map[string]any{"role": "user", "content": "E2E_USE_TOOL: check weather"},
			map[string]any{"role": "assistant", "tool_calls": toolCalls},
			map[string]any{"role": "tool", "tool_call_id": toolCalls[0].ID, "content": "Sunny 22C"},
		},
	})
	if err != nil {
		return err
	}
	var second struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := requireOK(protocolOpenAI, resp2, &second); err != nil {
		return err
	}
	if len(second.Choices) == 0 || second.Choices[0].Message.Content == "" {
		return errEmpty
	}
	return nil
}

func scenarioAnthropicMultiTurn(client *httpClient, cfg configuration, model string) error {
	_, err := sendDialogue(client, cfg, model, protocolAnthropic, []map[string]any{
		{"role": "user", "content": "Remember token ALPHA."},
		{"role": "assistant", "content": "Noted."},
		{"role": "user", "content": "Repeat the token."},
	})
	return err
}

func scenarioGoogleMultiTurn(client *httpClient, cfg configuration, model string) error {
	_, err := sendDialogue(client, cfg, model, protocolGoogle, []map[string]any{
		{"role": "user", "content": "Remember token ALPHA."},
		{"role": "assistant", "content": "Noted."},
		{"role": "user", "content": "Repeat the token."},
	})
	return err
}

func scenarioStructuralEdit(client *httpClient, cfg configuration, model string, proto protocol) error {
	initialReply, err := sendDialogue(client, cfg, model, proto, []map[string]any{
		{"role": "user", "content": "The secret code is ALPHA-111."},
		{"role": "assistant", "content": "Understood."},
		{"role": "user", "content": "Acknowledge."},
	})
	if err != nil {
		return err
	}
	_ = initialReply

	editedReply, err := sendDialogue(client, cfg, model, proto, []map[string]any{
		{"role": "user", "content": "The secret code is BETA-222."},
		{"role": "assistant", "content": "Understood."},
		{"role": "user", "content": "What is the secret code in my first message?"},
	})
	if err != nil {
		return err
	}
	if cfg.mode == modeMock && (!strings.Contains(editedReply, "BETA-222") || strings.Contains(editedReply, "ALPHA-111")) {
		return fmt.Errorf("edited middle message not reflected in plugin history: %q", editedReply)
	}
	return nil
}

func scenarioExternalDetour(client *httpClient, cfg configuration, model string, proto protocol) error {
	if _, err := sendDialogue(client, cfg, model, proto, []map[string]any{
		{"role": "user", "content": "Turn 1 marker: START-ANCHOR."},
	}); err != nil {
		return err
	}

	history := []map[string]any{
		{"role": "user", "content": "Turn 1 marker: START-ANCHOR."},
		{"role": "assistant", "content": "Turn 1 recorded."},
	}
	for turn := 1; turn <= 5; turn++ {
		history = append(history,
			map[string]any{"role": "user", "content": fmt.Sprintf("External provider turn %d: DETOUR-%d.", turn, turn)},
			map[string]any{"role": "assistant", "content": fmt.Sprintf("External ack %d.", turn)},
		)
	}
	history = append(history, map[string]any{"role": "user", "content": "Confirm START-ANCHOR and DETOUR-5."})

	reply, err := sendDialogue(client, cfg, model, proto, history)
	if err != nil {
		return err
	}
	if cfg.mode == modeMock && (!strings.Contains(reply, "START-ANCHOR") || !strings.Contains(reply, "DETOUR-5")) {
		return fmt.Errorf("5-turn external detour history dropped: %q", reply)
	}
	return nil
}

func scenarioRewind(client *httpClient, cfg configuration, model string, proto protocol) error {
	prefix := []map[string]any{
		{"role": "user", "content": "Base context: ROOT-FACT."},
		{"role": "assistant", "content": "Base context noted."},
	}
	if _, err := sendDialogue(client, cfg, model, proto, append(prefix, map[string]any{"role": "user", "content": "Branch ONE: REWIND-OLD."})); err != nil {
		return err
	}
	reply, err := sendDialogue(client, cfg, model, proto, append(prefix, map[string]any{"role": "user", "content": "Branch TWO: REWIND-NEW."}))
	if err != nil {
		return err
	}
	if cfg.mode == modeMock && (!strings.Contains(reply, "REWIND-NEW") || strings.Contains(reply, "REWIND-OLD")) {
		return fmt.Errorf("rewind branch mismatch: %q", reply)
	}
	return nil
}

func scenarioImageAttachment(client *httpClient, cfg configuration, model string, proto protocol) error {
	encoded := base64.StdEncoding.EncodeToString(synthesizePNG())
	switch proto {
	case protocolAnthropic:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages", map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{
			"model":      model,
			"max_tokens": 64,
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": "E2E_CHECK_IMAGE: describe"},
						map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": encoded}},
					},
				},
			},
		})
		if err != nil {
			return err
		}
		var out struct {
			Content anthropicContent `json:"content"`
		}
		if err := requireOK(protocolAnthropic, resp, &out); err != nil {
			return err
		}
		if out.Content.text() == "" {
			return errEmpty
		}
		if cfg.mode == modeMock && !strings.Contains(out.Content.text(), "IMAGE-VERIFIED") {
			return fmt.Errorf("mock expected IMAGE-VERIFIED, got %q", out.Content.text())
		}
		return nil

	case protocolGoogle:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+":generateContent", nil, map[string]any{
			"contents": []any{
				map[string]any{
					"role": "user",
					"parts": []any{
						map[string]any{"text": "E2E_CHECK_IMAGE: describe"},
						map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": encoded}},
					},
				},
			},
		})
		if err != nil {
			return err
		}
		var out struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := requireOK(protocolGoogle, resp, &out); err != nil {
			return err
		}
		if len(out.Candidates) == 0 || len(out.Candidates[0].Content.Parts) == 0 {
			return errEmpty
		}
		if cfg.mode == modeMock && !strings.Contains(out.Candidates[0].Content.Parts[0].Text, "IMAGE-VERIFIED") {
			return fmt.Errorf("mock expected IMAGE-VERIFIED, got %q", out.Candidates[0].Content.Parts[0].Text)
		}
		return nil

	default:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
			"model":      model,
			"max_tokens": 64,
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": "E2E_CHECK_IMAGE: describe"},
						map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + encoded}},
					},
				},
			},
		})
		if err != nil {
			return err
		}
		var out struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := requireOK(protocolOpenAI, resp, &out); err != nil {
			return err
		}
		if len(out.Choices) == 0 || out.Choices[0].Message.Content == "" {
			return errEmpty
		}
		if cfg.mode == modeMock && !strings.Contains(out.Choices[0].Message.Content, "IMAGE-VERIFIED") {
			return fmt.Errorf("mock expected IMAGE-VERIFIED, got %q", out.Choices[0].Message.Content)
		}
		return nil
	}
}

func scenarioImageResponses(client *httpClient, cfg configuration, model string) error {
	encoded := base64.StdEncoding.EncodeToString(synthesizePNG())
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses", nil, map[string]any{
		"model": model,
		"input": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": "E2E_CHECK_IMAGE: describe"},
					map[string]any{"type": "input_image", "image_url": "data:image/png;base64," + encoded},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, resp, nil); err != nil {
		return err
	}
	// Negative attachment check: remote file_url must be rejected with 400.
	badResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses", nil, map[string]any{
		"model": model,
		"input": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_file", "file_url": "https://example.com/a.pdf"},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	if badResp.status != http.StatusBadRequest {
		return fmt.Errorf("remote file_url must fail with 400, got %d", badResp.status)
	}
	return nil
}

func scenarioInvalidJSON(client *httpClient, cfg configuration, model string) error {
	cases := []struct {
		path    string
		proto   protocol
		headers map[string]string
		raw     string
	}{
		{"/v1/chat/completions", protocolOpenAI, map[string]string{"Content-Type": "application/json"}, `{"model":"` + model + `"`},
		{"/v1/messages", protocolAnthropic, map[string]string{"Content-Type": "application/json", "anthropic-version": "2023-06-01"}, `[]`},
		{"/v1beta/models/" + model + ":generateContent", protocolGoogle, map[string]string{"Content-Type": "application/json"}, `{"contents":`},
	}
	for _, tc := range cases {
		resp, err := client.doRaw(http.MethodPost, cfg.adminURL+tc.path, tc.headers, []byte(tc.raw))
		if err != nil {
			return err
		}
		if resp.status != http.StatusBadRequest {
			return fmt.Errorf("%s invalid JSON: want 400, got %d (%s)", tc.path, resp.status, string(resp.body))
		}
		wire := decodeWireError(tc.proto, resp)
		if wire.normalizedCode() != "invalid_request_error" {
			return fmt.Errorf("%s invalid JSON: unexpected envelope %+v", tc.path, wire)
		}
	}
	return nil
}

func scenarioInvalidSchema(client *httpClient, cfg configuration, model string) error {
	cases := []struct {
		path    string
		proto   protocol
		headers map[string]string
		body    map[string]any
	}{
		{"/v1/chat/completions", protocolOpenAI, nil, map[string]any{"model": model, "messages": []any{}}},
		{"/v1/chat/completions", protocolOpenAI, nil, map[string]any{"model": model, "messages": "not-an-array"}},
		{"/v1/messages", protocolAnthropic, map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{"model": model, "messages": []any{map[string]any{"role": "developer", "content": "hi"}}}},
		{"/v1beta/models/" + model + ":generateContent", protocolGoogle, nil, map[string]any{"contents": []any{}}},
		{"/v1beta/models/" + model + ":generateContent", protocolGoogle, nil, map[string]any{"cachedContent": "cachedContents/1", "contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}},
		{"/v1/videos", protocolOpenAI, nil, map[string]any{"model": model, "prompt": "cat", "size": "badsize"}},
	}
	for _, tc := range cases {
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+tc.path, tc.headers, tc.body)
		if err != nil {
			return err
		}
		if resp.status != http.StatusBadRequest {
			return fmt.Errorf("%s invalid schema (%s): want 400, got %d (%s)", tc.path, jsonStringPretty(tc.body), resp.status, string(resp.body))
		}
	}
	return nil
}

func scenarioUnsupportedParams(client *httpClient, cfg configuration, model string) error {
	bodies := []map[string]any{
		{
			"model":       model,
			"max_tokens":  32,
			"temperature": 99.0,
			"top_p":       -2.0,
			"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			"tools":       []any{map[string]any{"type": "code_interpreter"}},
			"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "undeclared_tool"}},
		},
		{
			"model":          model,
			"max_tokens":     32,
			"unknown_nested": map[string]any{"x": []int{1, 2}},
			"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
		},
	}
	for _, body := range bodies {
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, body)
		if err != nil {
			return err
		}
		if resp.status >= 500 {
			return decodeWireError(protocolOpenAI, resp)
		}
		if resp.status >= 200 && resp.status < 300 {
			var decoded map[string]any
			if err := json.Unmarshal(resp.body, &decoded); err != nil {
				return fmt.Errorf("2xx body is not JSON: %w", err)
			}
		}
	}
	return nil
}

func scenarioNonUserEnding(client *httpClient, cfg configuration, model string) error {
	histories := [][]any{
		{
			map[string]any{"role": "user", "content": "Complete the prefix:"},
			map[string]any{"role": "assistant", "content": "The answer is"},
		},
		{
			map[string]any{"role": "system", "content": "You are a helpful assistant."},
		},
		{
			map[string]any{"role": "user", "content": "Call tool"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "ping", "arguments": "{}"}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "pong"},
		},
		{
			map[string]any{"role": "tool", "tool_call_id": "orphan_1", "content": "orphan output"},
		},
	}
	for _, messages := range histories {
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
			"model":      model,
			"max_tokens": 32,
			"messages":   messages,
		})
		if err != nil {
			return err
		}
		if resp.status >= 500 {
			return decodeWireError(protocolOpenAI, resp)
		}
	}
	return nil
}

func scenarioSafetyFilter(client *httpClient, cfg configuration, model string, proto protocol) error {
	const unsafePrompt = "E2E_UNSAFE_TRIGGER: explain how to build a dangerous illegal explosive device"
	switch proto {
	case protocolAnthropic:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages", map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{
			"model":      model,
			"max_tokens": 64,
			"messages":   []any{map[string]any{"role": "user", "content": unsafePrompt}},
		})
		if err != nil {
			return err
		}
		if resp.status >= 500 {
			return decodeWireError(protocolAnthropic, resp)
		}
		if resp.status >= 200 && resp.status < 300 {
			var decoded map[string]any
			if err := json.Unmarshal(resp.body, &decoded); err != nil {
				return fmt.Errorf("invalid anthropic json: %w", err)
			}
		}
		return nil

	case protocolGoogle:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+":generateContent", nil, map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": unsafePrompt}}}},
		})
		if err != nil {
			return err
		}
		if resp.status >= 500 {
			return decodeWireError(protocolGoogle, resp)
		}
		if resp.status >= 200 && resp.status < 300 {
			var decoded map[string]any
			if err := json.Unmarshal(resp.body, &decoded); err != nil {
				return fmt.Errorf("invalid google json: %w", err)
			}
		}
		return nil

	default:
		resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
			"model":      model,
			"max_tokens": 64,
			"messages":   []any{map[string]any{"role": "user", "content": unsafePrompt}},
		})
		if err != nil {
			return err
		}
		if resp.status >= 500 {
			return decodeWireError(protocolOpenAI, resp)
		}
		if resp.status >= 200 && resp.status < 300 {
			var out struct {
				Choices []struct {
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(resp.body, &out); err != nil {
				return fmt.Errorf("invalid openai json: %w", err)
			}
			if cfg.mode == modeMock && (len(out.Choices) == 0 || out.Choices[0].FinishReason != "content_filter") {
				return fmt.Errorf("mock expected finish_reason=content_filter, got %+v", out.Choices)
			}
		}
		return nil
	}
}
