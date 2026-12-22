package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func chatBody(model string, stream bool) map[string]any {
	body := map[string]any{
		"model":      model,
		"messages":   []any{map[string]any{"role": "user", "content": "Reply with: ok"}},
		"max_tokens": 64,
	}
	if stream {
		body["stream"] = true
	}
	return body
}

func synthesizeWAV() []byte {
	encodeUint16 := func(number int) []byte { return []byte{byte(number), byte(number >> 8)} }
	encodeUint32 := func(number int) []byte {
		return []byte{byte(number), byte(number >> 8), byte(number >> 16), byte(number >> 24)}
	}
	output := []byte("RIFF")
	output = append(output, encodeUint32(36)...)
	output = append(output, []byte("WAVEfmt ")...)
	output = append(output, encodeUint32(16)...)
	output = append(output, encodeUint16(1)...)
	output = append(output, encodeUint16(1)...)
	output = append(output, encodeUint32(8000)...)
	output = append(output, encodeUint32(16000)...)
	output = append(output, encodeUint16(2)...)
	output = append(output, encodeUint16(16)...)
	output = append(output, []byte("data")...)
	output = append(output, encodeUint32(0)...)
	return output
}

// testImageSide is the side of the synthetic test image in pixels. Groq
// refuses images under 32 pixels per side.
const testImageSide = 64

func synthesizePNG() []byte {
	canvas := image.NewRGBA(image.Rect(0, 0, testImageSide, testImageSide))
	for y := 0; y < testImageSide; y++ {
		for x := 0; x < testImageSide; x++ {
			canvas.Set(x, y, color.RGBA{R: 220, G: 40, B: 40, A: 255})
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, canvas)
	return buffer.Bytes()
}

func runAuthAndModelSuites(client *httpClient, testConfiguration configuration, report *report, sampleModel string) {
	if !testConfiguration.targets["auth"] && !testConfiguration.targets["models"] {
		return
	}
	allToken, cleanupAll, err := createEphemeralToken(client, testConfiguration.adminURL, "e2e-all", map[string]any{
		"allow_all_providers":   true,
		"allow_all_models":      true,
		"allow_all_credentials": true,
	})
	if err != nil {
		report.add("router", "-", "auth-provision", statusFail, err.Error(), 0)
		return
	}
	defer cleanupAll()

	if testConfiguration.targets["auth"] {
		runAuthSuite(client, testConfiguration, report, allToken.token, sampleModel)
	}
	if testConfiguration.targets["models"] {
		runModelDiscoverySuite(client, testConfiguration, report, allToken.token)
	}
}

func runAuthSuite(client *httpClient, testConfiguration configuration, report *report, allToken, sampleModel string) {
	run := func(target string, check func() error) {
		start := time.Now()
		if err := check(); err != nil {
			report.add("router", "-", target, statusFail, err.Error(), time.Since(start))
			return
		}
		report.add("router", "-", target, statusExpectedReject, "", time.Since(start))
	}

	run("auth-missing-401-openai", func() error {
		resp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1/chat/completions", nil, chatBody(sampleModel, false))
		if err != nil {
			return err
		}
		if resp.status != http.StatusUnauthorized {
			return fmt.Errorf("want 401, got %d (%s)", resp.status, string(resp.body))
		}
		return nil
	})

	run("auth-missing-401-anthropic", func() error {
		resp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1/messages", map[string]string{
			"anthropic-version": "2023-06-01",
		}, map[string]any{"model": sampleModel, "max_tokens": 16, "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		if err != nil {
			return err
		}
		if resp.status != http.StatusUnauthorized {
			return fmt.Errorf("want 401, got %d", resp.status)
		}
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.normalizedCode() != "invalid_request_error" {
			return fmt.Errorf("want invalid_request_error, got %q (%s)", wire.normalizedCode(), string(resp.body))
		}
		return nil
	})

	run("auth-missing-401-google", func() error {
		resp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1beta/models/"+sampleModel+":generateContent", nil, map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
		})
		if err != nil {
			return err
		}
		if resp.status != http.StatusUnauthorized {
			return fmt.Errorf("want 401, got %d", resp.status)
		}
		wire := decodeWireError(protocolGoogle, resp)
		if wire.rpcStatus != "UNAUTHENTICATED" {
			return fmt.Errorf("want google UNAUTHENTICATED, got %q", wire.rpcStatus)
		}
		return nil
	})

	run("auth-unknown-route-json-404", func() error {
		resp, err := client.doJSON(http.MethodGet, testConfiguration.publicURL+"/v1/nonexistent-e2e-route", map[string]string{
			"Authorization": "Bearer " + allToken,
		}, nil)
		if err != nil {
			return err
		}
		if resp.status != http.StatusNotFound || !strings.Contains(resp.contentType, "application/json") {
			return fmt.Errorf("want JSON 404, got %d (%s)", resp.status, resp.contentType)
		}
		return nil
	})

	restrictedToken, cleanupRestricted, err := createEphemeralToken(client, testConfiguration.adminURL, "e2e-restricted", map[string]any{
		"allowed_providers": []string{"virtual"},
	})
	if err != nil {
		report.add("router", "-", "auth-restricted-provision", statusFail, err.Error(), 0)
		return
	}
	defer cleanupRestricted()

	run("auth-rule-provider-deny-403", func() error {
		resp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1/chat/completions", map[string]string{
			"x-api-key": restrictedToken.token,
		}, chatBody(sampleModel, false))
		if err != nil {
			return err
		}
		if resp.status != http.StatusForbidden {
			return fmt.Errorf("want 403, got %d (%s)", resp.status, string(resp.body))
		}
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.code != "provider_not_allowed" {
			return fmt.Errorf("want provider_not_allowed, got %q", wire.code)
		}
		return nil
	})
}

func runModelDiscoverySuite(client *httpClient, testConfiguration configuration, report *report, allToken string) {
	authHeaders := map[string]string{"Authorization": "Bearer " + allToken}
	run := func(target string, check func() error) {
		start := time.Now()
		if err := check(); err != nil {
			report.add("router", "-", target, statusFail, err.Error(), time.Since(start))
			return
		}
		report.add("router", "-", target, statusPass, "", time.Since(start))
	}

	run("models-openai-list-head-options", func() error {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
			resp, err := client.do(method, testConfiguration.publicURL+"/v1/models", authHeaders, nil)
			if err != nil {
				return err
			}
			if resp.status < 200 || resp.status >= 300 {
				return fmt.Errorf("%s /v1/models: http %d", method, resp.status)
			}
		}
		return nil
	})

	run("models-anthropic-shape", func() error {
		headers := map[string]string{"x-api-key": allToken, "anthropic-version": "2023-06-01"}
		resp, err := client.do(http.MethodGet, testConfiguration.publicURL+"/v1/models", headers, nil)
		if err != nil {
			return err
		}
		return requireOK(protocolAnthropic, resp, nil)
	})

	run("models-retrieve-slashed", func() error {
		// The model comes from a fresh list: the import check of a new provider
		// may have disabled a model listed at the start of the run.
		listed, err := client.do(http.MethodGet, testConfiguration.publicURL+"/v1/models", authHeaders, nil)
		if err != nil {
			return err
		}
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := requireOK(protocolOpenAI, listed, &list); err != nil {
			return err
		}
		if len(list.Data) == 0 {
			return fmt.Errorf("/v1/models lists no model")
		}
		resp, err := client.do(http.MethodGet, testConfiguration.publicURL+"/v1/models/"+list.Data[0].ID, authHeaders, nil)
		if err != nil {
			return err
		}
		return requireOK(protocolOpenAI, resp, nil)
	})

	run("models-google-v1beta-and-internal", func() error {
		resp, err := client.do(http.MethodGet, testConfiguration.publicURL+"/v1beta/models?key="+url.QueryEscape(allToken), nil, nil)
		if err != nil {
			return err
		}
		if err := requireOK(protocolGoogle, resp, nil); err != nil {
			return err
		}
		loadResp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1internal:loadCodeAssist", map[string]string{
			"x-goog-api-key": allToken,
		}, map[string]any{})
		if err != nil {
			return err
		}
		if err := requireOK(protocolGoogle, loadResp, nil); err != nil {
			return err
		}
		fetchResp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1internal:fetchAvailableModels", map[string]string{
			"x-goog-api-key": allToken,
		}, map[string]any{})
		if err != nil {
			return err
		}
		return requireOK(protocolGoogle, fetchResp, nil)
	})

	run("models-post-rejected-404", func() error {
		resp, err := client.doJSON(http.MethodPost, testConfiguration.publicURL+"/v1/models", authHeaders, map[string]any{})
		if err != nil {
			return err
		}
		if resp.status != http.StatusNotFound {
			return fmt.Errorf("POST /v1/models: want 404, got %d", resp.status)
		}
		return nil
	})
}

func runPluginEndpoints(client *httpClient, testConfiguration configuration, report *report, pool *modelPool, pluginType, providerID string, credentials []credentialCandidate, models []modelView) {
	if testConfiguration.targets["dashboard"] {
		checkCredentialTest(client, testConfiguration, report, pluginType, credentials, models)
		pool.run("dashboard-chat", "chat/completions", func(model string) error {
			return checkDashboardChat(client, testConfiguration, model)
		})
		pool.run("dashboard-model-test", "chat/completions", func(model string) error {
			return checkDashboardModelTest(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["openai"] {
		pool.run("openai-chat", "chat/completions", func(model string) error {
			return checkOpenAIChat(client, testConfiguration, model)
		})
		pool.runStream("openai-chat-stream", "openai-chat", "chat/completions", func(model string) error {
			return checkOpenAIChatStream(client, testConfiguration, model)
		})
		pool.run("openai-completions", "chat/completions", func(model string) error {
			return checkLegacyCompletions(client, testConfiguration, model, false)
		})
		pool.runStream("openai-completions-stream", "openai-completions", "chat/completions", func(model string) error {
			return checkLegacyCompletions(client, testConfiguration, model, true)
		})
	}

	if testConfiguration.targets["responses"] {
		pool.run("openai-responses", "chat/completions", func(model string) error {
			return checkResponsesLifecycle(client, testConfiguration, model, false)
		})
		pool.runStream("openai-responses-stream", "openai-responses", "chat/completions", func(model string) error {
			return checkResponsesLifecycle(client, testConfiguration, model, true)
		})
		pool.run("openai-responses-continue", "chat/completions", func(model string) error {
			return checkResponsesContinue(client, testConfiguration, model)
		})
		pool.run("openai-conversations", "chat/completions", func(model string) error {
			return checkConversationsLifecycle(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["assistants"] {
		pool.run("openai-assistants-threads", "chat/completions", func(model string) error {
			return checkAssistantsAndThreads(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["anthropic"] {
		pool.run("anthropic-messages", "chat/completions", func(model string) error {
			return checkAnthropicMessages(client, testConfiguration, model, false)
		})
		pool.runStream("anthropic-messages-stream", "anthropic-messages", "chat/completions", func(model string) error {
			return checkAnthropicMessages(client, testConfiguration, model, true)
		})
		pool.run("anthropic-count-tokens", "chat/completions", func(model string) error {
			return checkAnthropicCountTokens(client, testConfiguration, model)
		})
		pool.run("anthropic-complete", "chat/completions", func(model string) error {
			return checkAnthropicComplete(client, testConfiguration, model)
		})
		pool.run("anthropic-batches", "chat/completions", func(model string) error {
			return checkAnthropicBatches(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["google"] {
		pool.run("google-generate", "chat/completions", func(model string) error {
			return checkGoogleGenerate(client, testConfiguration, model, false)
		})
		pool.runStream("google-stream-sse", "google-generate", "chat/completions", func(model string) error {
			return checkGoogleGenerate(client, testConfiguration, model, true)
		})
		pool.run("google-count-tokens", "chat/completions", func(model string) error {
			return checkGoogleCountTokens(client, testConfiguration, model)
		})
		pool.run("google-internal", "chat/completions", func(model string) error {
			return checkGoogleInternal(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["media"] {
		pool.run("audio-transcribe-srt", "audio/transcriptions", func(model string) error {
			return checkTranscribeSRT(client, testConfiguration, model)
		})
		pool.run("audio-transcribe-json", "audio/transcriptions", func(model string) error {
			return checkTranscribeOpenRouterJSON(client, testConfiguration, model)
		})
		pool.run("audio-translations", "audio/transcriptions", func(model string) error {
			return checkTranslations(client, testConfiguration, model)
		})
		pool.run("audio-speech", "audio/speech", func(model string) error {
			return checkSpeech(client, testConfiguration, model)
		})
		pool.run("images-generations", "images/generations", func(model string) error {
			return checkImage(client, testConfiguration, model)
		})
		pool.run("images-edits", "images/generations", func(model string) error {
			return checkImageEdit(client, testConfiguration, model)
		})
		pool.run("images-variations", "images/generations", func(model string) error {
			return checkImageVariation(client, testConfiguration, model)
		})
		pool.run("embeddings-openai", "embeddings", func(model string) error {
			return checkEmbeddings(client, testConfiguration, model)
		})
		pool.run("embeddings-google", "embeddings", func(model string) error {
			return checkGoogleEmbeddings(client, testConfiguration, model)
		})
		pool.run("moderations", "moderations", func(model string) error {
			return checkModerations(client, testConfiguration, model)
		})
		pool.run("videos", "videos", func(model string) error {
			return checkVideo(client, testConfiguration, model)
		})
	}

	if testConfiguration.targets["negative"] {
		pool.runExpectedReject("gate-transcribe", "chat/completions", func(model string) error {
			return checkEndpointGateTranscribe(client, testConfiguration, model)
		})
		pool.runExpectedReject("gate-video", "chat/completions", func(model string) error {
			return checkEndpointGateVideo(client, testConfiguration, model)
		})
		pool.runExpectedReject("gate-stream", "non-streaming chat", func(model string) error {
			return checkStreamGate(client, testConfiguration, model)
		})
		pool.runExpectedReject("gate-message-cap", "capped chat", func(model string) error {
			return checkMessageCapGate(client, testConfiguration, model, pool.messageCap(model))
		})
	}

	if testConfiguration.targets["virtual"] {
		pool.run("virtual-chat", "chat/completions", func(model string) error {
			var members []string
			if testConfiguration.mode == modeMock {
				members = []string{"e2e-limited/limited-quota", model}
			} else {
				members = []string{model}
			}
			vmID, cleanupVM, err := createVirtualModel(client, testConfiguration.adminURL, testConfiguration.virtualModelName, members)
			if err != nil {
				return err
			}
			defer cleanupVM()
			return checkOpenAIChat(client, testConfiguration, "virtual/"+vmID)
		})
	}
}

func checkOpenAIChat(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, chatBody(model, false))
	if err != nil {
		return err
	}
	var output struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := requireOK(protocolOpenAI, resp, &output); err != nil {
		return err
	}
	if len(output.Choices) == 0 || output.Choices[0].Message.Content == "" {
		return errEmpty
	}
	return nil
}

func checkOpenAIChatStream(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, chatBody(model, true))
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolOpenAI, resp)
	}
	frames, err := parseSSEFrames(resp.body)
	if err != nil {
		return err
	}
	for _, frame := range frames {
		if frame.data == "[DONE]" {
			return nil
		}
	}
	return fmt.Errorf("openai stream ended without [DONE]")
}

func checkLegacyCompletions(client *httpClient, cfg configuration, model string, stream bool) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/completions", nil, map[string]any{
		"model": model, "prompt": "Say ok", "max_tokens": 32, "stream": stream,
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolOpenAI, resp)
	}
	if stream {
		frames, err := parseSSEFrames(resp.body)
		if err != nil {
			return err
		}
		for _, frame := range frames {
			if frame.data == "[DONE]" {
				return nil
			}
		}
		return fmt.Errorf("legacy completions stream without [DONE]")
	}
	var out struct {
		Choices []struct {
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := requireOK(protocolOpenAI, resp, &out); err != nil {
		return err
	}
	if len(out.Choices) == 0 || out.Choices[0].Text == "" {
		return errEmpty
	}
	return nil
}

func checkResponsesLifecycle(client *httpClient, cfg configuration, model string, stream bool) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses", nil, map[string]any{
		"model": model, "input": "Reply with: ok", "max_output_tokens": 64, "stream": stream,
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolOpenAI, resp)
	}
	if stream {
		frames, err := parseSSEFrames(resp.body)
		if err != nil {
			return err
		}
		for _, frame := range frames {
			if frame.event == "response.completed" {
				return nil
			}
		}
		return fmt.Errorf("responses stream missing response.completed")
	}
	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := requireOK(protocolOpenAI, resp, &created); err != nil {
		return err
	}
	if created.ID == "" {
		return fmt.Errorf("responses create returned empty id")
	}
	for _, path := range []string{"/v1/responses/" + created.ID, "/v1/responses/" + created.ID + "/input_items"} {
		getResp, err := client.doJSON(http.MethodGet, cfg.adminURL+path, nil, nil)
		if err != nil {
			return err
		}
		if err := requireOK(protocolOpenAI, getResp, nil); err != nil {
			return err
		}
	}
	tokensResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses/input_tokens", nil, map[string]any{"model": model, "input": "hello"})
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, tokensResp, nil); err != nil {
		return err
	}
	compactResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses/compact", nil, map[string]any{"response_id": created.ID})
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, compactResp, nil)
}

// checkResponsesContinue continues a stored response. The mock echoes how many
// messages reached it: the first question, its answer and the next question.
func checkResponsesContinue(client *httpClient, cfg configuration, model string) error {
	previous := ""
	for _, input := range []string{"Reply with: ok", "Reply with: ok again"} {
		body := map[string]any{"model": model, "input": input, "max_output_tokens": 64}
		if previous != "" {
			body["previous_response_id"] = previous
		}
		response, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/responses", nil, body)
		if err != nil {
			return err
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := requireOK(protocolOpenAI, response, &created); err != nil {
			return err
		}
		if cfg.mode == modeMock && previous != "" && !strings.Contains(string(response.body), "count=3") {
			return fmt.Errorf("the previous response did not reach the model: %s", string(response.body))
		}
		previous = created.ID
	}
	return nil
}

func checkConversationsLifecycle(client *httpClient, cfg configuration, _ string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/conversations", nil, map[string]any{"metadata": map[string]string{"suite": "e2e"}})
	if err != nil {
		return err
	}
	var conv struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, resp, &conv); err != nil {
		return err
	}
	defer func() { _, _ = client.doJSON(http.MethodDelete, cfg.adminURL+"/v1/conversations/"+conv.ID, nil, nil) }()
	itemsResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/conversations/"+conv.ID+"/items", nil, map[string]any{
		"items": []any{map[string]any{"type": "message", "role": "user", "content": "hello"}},
	})
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, itemsResp, nil); err != nil {
		return err
	}
	listResp, err := client.doJSON(http.MethodGet, cfg.adminURL+"/v1/conversations/"+conv.ID+"/items", nil, nil)
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, listResp, nil)
}

func checkAssistantsAndThreads(client *httpClient, cfg configuration, model string) error {
	asstResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/assistants", nil, map[string]any{"model": model, "name": "e2e-assistant"})
	if err != nil {
		return err
	}
	var asst struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, asstResp, &asst); err != nil {
		return err
	}
	defer func() { _, _ = client.doJSON(http.MethodDelete, cfg.adminURL+"/v1/assistants/"+asst.ID, nil, nil) }()

	threadResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/threads", nil, map[string]any{})
	if err != nil {
		return err
	}
	var thread struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, threadResp, &thread); err != nil {
		return err
	}
	defer func() { _, _ = client.doJSON(http.MethodDelete, cfg.adminURL+"/v1/threads/"+thread.ID, nil, nil) }()

	msgResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/threads/"+thread.ID+"/messages", nil, map[string]any{"role": "user", "content": "Reply with: ok"})
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, msgResp, nil); err != nil {
		return err
	}
	runResp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/threads/"+thread.ID+"/runs", nil, map[string]any{"assistant_id": asst.ID})
	if err != nil {
		return err
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, runResp, &run); err != nil {
		return err
	}
	getRunResp, err := client.doJSON(http.MethodGet, cfg.adminURL+"/v1/threads/"+thread.ID+"/runs/"+run.ID, nil, nil)
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, getRunResp, nil)
}

func checkAnthropicMessages(client *httpClient, cfg configuration, model string, stream bool) error {
	headers := map[string]string{"anthropic-version": "2023-06-01"}
	body := map[string]any{
		"model":      model,
		"max_tokens": 64,
		"messages":   []any{map[string]any{"role": "user", "content": "Reply with: ok"}},
		"stream":     stream,
	}
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages", headers, body)
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolAnthropic, resp)
	}
	if stream {
		frames, err := parseSSEFrames(resp.body)
		if err != nil {
			return err
		}
		for _, frame := range frames {
			if frame.event == "message_stop" {
				return nil
			}
		}
		return fmt.Errorf("anthropic stream without message_stop")
	}
	var output struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := requireOK(protocolAnthropic, resp, &output); err != nil {
		return err
	}
	if len(output.Content) == 0 {
		return errEmpty
	}
	return nil
}

func checkAnthropicCountTokens(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages/count_tokens", map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{
		"model": model, "messages": []any{map[string]any{"role": "user", "content": "hello world"}},
	})
	if err != nil {
		return err
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := requireOK(protocolAnthropic, resp, &out); err != nil {
		return err
	}
	if out.InputTokens <= 0 {
		return fmt.Errorf("expected positive token count, got %d", out.InputTokens)
	}
	return nil
}

func checkAnthropicComplete(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/complete", map[string]string{"anthropic-version": "2023-06-01"}, map[string]any{
		"model": model, "prompt": "\n\nHuman: Say ok\n\nAssistant:", "max_tokens_to_sample": 32,
	})
	if err != nil {
		return err
	}
	var out struct {
		Completion string `json:"completion"`
	}
	if err := requireOK(protocolAnthropic, resp, &out); err != nil {
		return err
	}
	if out.Completion == "" {
		return errEmpty
	}
	return nil
}

func checkAnthropicBatches(client *httpClient, cfg configuration, model string) error {
	headers := map[string]string{"anthropic-version": "2023-06-01"}
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/messages/batches", headers, map[string]any{
		"requests": []any{map[string]any{
			"custom_id": "item-1",
			"params": map[string]any{
				"model": model, "max_tokens": 32,
				"messages": []any{map[string]any{"role": "user", "content": "Say ok"}},
			},
		}},
	})
	if err != nil {
		return err
	}
	var batch struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolAnthropic, resp, &batch); err != nil {
		return err
	}
	defer func() {
		_, _ = client.doJSON(http.MethodDelete, cfg.adminURL+"/v1/messages/batches/"+batch.ID, headers, nil)
	}()
	resResp, err := client.doJSON(http.MethodGet, cfg.adminURL+"/v1/messages/batches/"+batch.ID+"/results", headers, nil)
	if err != nil {
		return err
	}
	if resResp.status < 200 || resResp.status >= 300 {
		return decodeWireError(protocolAnthropic, resResp)
	}
	if !strings.Contains(string(resResp.body), "item-1") {
		return fmt.Errorf("batch results missing item-1")
	}
	return nil
}

func checkGoogleGenerate(client *httpClient, cfg configuration, model string, stream bool) error {
	action := ":generateContent"
	if stream {
		action = ":streamGenerateContent?alt=sse"
	}
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+action, nil, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Reply with: ok"}}}},
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolGoogle, resp)
	}
	if stream {
		frames, err := parseSSEFrames(resp.body)
		if err != nil {
			return err
		}
		if len(frames) == 0 {
			return errEmpty
		}
		return nil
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
	return nil
}

func checkGoogleCountTokens(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+":countTokens", nil, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello world"}}}},
	})
	if err != nil {
		return err
	}
	var out struct {
		TotalTokens int `json:"totalTokens"`
	}
	if err := requireOK(protocolGoogle, resp, &out); err != nil {
		return err
	}
	if out.TotalTokens <= 0 {
		return fmt.Errorf("totalTokens = %d", out.TotalTokens)
	}
	return nil
}

func checkGoogleInternal(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1internal:generateContent", nil, map[string]any{
		"model": model,
		"request": map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Reply with: ok"}}}},
		},
	})
	if err != nil {
		return err
	}
	var out struct {
		Response struct {
			Candidates []any `json:"candidates"`
		} `json:"response"`
	}
	if err := requireOK(protocolGoogle, resp, &out); err != nil {
		return err
	}
	if len(out.Response.Candidates) == 0 {
		return errEmpty
	}
	return nil
}

func checkDashboardChat(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/api/llm-router/dashboard/chat/completions", nil, chatBody(model, false))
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
		if resp.status == http.StatusPaymentRequired {
			return &wireError{status: resp.status, code: "payment_required"}
		}
		if probeErr := checkOpenAIChat(client, cfg, model); probeErr != nil {
			return probeErr
		}
		return err
	}
	if len(out.Choices) == 0 {
		return errEmpty
	}
	return nil
}

func checkDashboardModelTest(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/api/llm-router/dashboard/models/test", nil, map[string]any{
		"model_id": model,
	})
	if err != nil {
		return err
	}
	var result struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := requireOK(protocolOpenAI, resp, &result); err != nil {
		return err
	}
	if result.OK || result.Code == "unsupported" {
		return nil
	}
	if skipCodes[result.Code] {
		return &wireError{status: http.StatusBadGateway, code: result.Code, message: result.Error}
	}
	return fmt.Errorf("model test failed (%s): %s", result.Code, result.Error)
}

func checkCredentialTest(client *httpClient, cfg configuration, r *report, pluginType string, credentials []credentialCandidate, models []modelView) {
	var chat []string
	for _, view := range models {
		if !view.Disabled && view.serves("chat/completions") {
			chat = append(chat, view.Name)
		}
	}
	if len(chat) == 0 {
		r.add(pluginType, "-", "credential-test", statusSkip, "no chat model to probe", 0)
		return
	}
	if len(credentials) == 0 {
		r.add(pluginType, "-", "credential-test", statusSkip, "no credential to probe", 0)
		return
	}
	var sawAuth bool
	reason := "no models to try"
	for _, credential := range credentials {
		for _, modelName := range chat {
			start := time.Now()
			resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/api/llm-router/dashboard/credentials/"+credential.ID+"/test", nil, map[string]any{
				"model": modelName,
			})
			if err != nil {
				r.add(pluginType, modelName, "credential-test", statusFail, err.Error(), time.Since(start))
				return
			}
			var result struct {
				OK    bool   `json:"ok"`
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := requireOK(protocolOpenAI, resp, &result); err != nil {
				r.add(pluginType, modelName, "credential-test", statusFail, err.Error(), time.Since(start))
				return
			}
			if result.OK {
				r.add(pluginType, modelName, "credential-test", statusPass, "key "+credential.Label, time.Since(start))
				return
			}
			if result.Code == "auth_error" {
				sawAuth = true
				reason = "auth_error on key " + credential.Label
				break
			}
			if skipCodes[result.Code] || result.Code == "unsupported" || result.Code == "invalid_request_error" || result.Code == "rate_limit" {
				reason = result.Code + " on " + modelName
				continue
			}
			r.add(pluginType, modelName, "credential-test", statusFail, result.Error, time.Since(start))
			return
		}
	}
	if sawAuth {
		r.add(pluginType, "-", "credential-test", statusFail, reason, 0)
		return
	}
	r.add(pluginType, "-", "credential-test", statusSkip, reason, 0)
}

func checkTranscribeSRT(client *httpClient, cfg configuration, model string) error {
	resp, err := client.postMultipart(cfg.adminURL+"/v1/audio/transcriptions", nil, map[string]string{
		"model": model, "response_format": "srt",
	}, "file", "e2e.wav", synthesizeWAV())
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolOpenAI, resp)
	}
	if !strings.Contains(string(resp.body), "-->") {
		return fmt.Errorf("srt without cue timing")
	}
	return nil
}

func checkTranscribeOpenRouterJSON(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/audio/transcriptions", nil, map[string]any{
		"model": model,
		"input_audio": map[string]any{
			"data":   base64.StdEncoding.EncodeToString(synthesizeWAV()),
			"format": "wav",
		},
	})
	if err != nil {
		return err
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := requireOK(protocolOpenAI, resp, &out); err != nil {
		return err
	}
	if out.Text == "" {
		return errEmpty
	}
	return nil
}

func checkTranslations(client *httpClient, cfg configuration, model string) error {
	resp, err := client.postMultipart(cfg.adminURL+"/v1/audio/translations", nil, map[string]string{
		"model": model, "response_format": "json",
	}, "file", "e2e.wav", synthesizeWAV())
	if err != nil {
		return err
	}
	var out struct {
		Text string `json:"text"`
	}
	return requireOK(protocolOpenAI, resp, &out)
}

func checkSpeech(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/audio/speech", nil, map[string]any{
		"model": model, "input": "hi",
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		return decodeWireError(protocolOpenAI, resp)
	}
	if len(resp.body) == 0 {
		return fmt.Errorf("empty audio")
	}
	return nil
}

func checkImage(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/images/generations", nil, map[string]any{
		"model": model, "prompt": "a red square", "n": 1, "response_format": "url",
	})
	if err != nil {
		return err
	}
	var out struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if err := requireOK(protocolOpenAI, resp, &out); err != nil {
		return err
	}
	if len(out.Data) == 0 || (out.Data[0].URL == "" && out.Data[0].B64JSON == "") {
		return fmt.Errorf("empty image data")
	}
	return nil
}

func checkImageEdit(client *httpClient, cfg configuration, model string) error {
	resp, err := client.postMultipart(cfg.adminURL+"/v1/images/edits", nil, map[string]string{
		"model": model, "prompt": "add blue border", "n": "1",
	}, "image", "e2e.png", synthesizePNG())
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, resp, nil)
}

func checkImageVariation(client *httpClient, cfg configuration, model string) error {
	resp, err := client.postMultipart(cfg.adminURL+"/v1/images/variations", nil, map[string]string{
		"model": model, "n": "1",
	}, "image", "e2e.png", synthesizePNG())
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, resp, nil)
}

func checkEmbeddings(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/embeddings", nil, map[string]any{
		"model": model, "input": []string{"hi"}, "encoding_format": "base64",
	})
	if err != nil {
		return err
	}
	var out struct {
		Data []struct {
			Embedding any `json:"embedding"`
		} `json:"data"`
	}
	if err := requireOK(protocolOpenAI, resp, &out); err != nil {
		return err
	}
	if len(out.Data) == 0 {
		return fmt.Errorf("empty embeddings")
	}
	encoded, ok := out.Data[0].Embedding.(string)
	if !ok || encoded == "" {
		return fmt.Errorf("base64 embedding must be a non-empty string")
	}
	return nil
}

func checkGoogleEmbeddings(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1beta/models/"+model+":embedContent", nil, map[string]any{
		"content": map[string]any{"parts": []any{map[string]any{"text": "hi"}}},
	})
	if err != nil {
		return err
	}
	return requireOK(protocolGoogle, resp, nil)
}

func checkModerations(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/moderations", nil, map[string]any{
		"model": model, "input": "hello world",
	})
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, resp, nil)
}

func checkVideo(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/videos", nil, map[string]any{
		"model": model, "prompt": "a cat", "duration": 1,
	})
	if err != nil {
		return err
	}
	var submission struct {
		ID         string `json:"id"`
		PollingURL string `json:"polling_url"`
	}
	if err := requireOK(protocolOpenAI, resp, &submission); err != nil {
		return err
	}
	if submission.ID == "" || submission.PollingURL == "" {
		return fmt.Errorf("video submit without job id")
	}
	pollingURL := submission.PollingURL
	if !strings.HasPrefix(pollingURL, "http") {
		pollingURL = cfg.adminURL + pollingURL
	}
	pollResp, err := client.doJSON(http.MethodGet, pollingURL, nil, nil)
	if err != nil {
		return err
	}
	var job struct {
		Status string `json:"status"`
	}
	if err := requireOK(protocolOpenAI, pollResp, &job); err != nil {
		return err
	}
	if job.Status != "completed" {
		return fmt.Errorf("video job status %q, want completed", job.Status)
	}
	contentResp, err := client.do(http.MethodGet, cfg.adminURL+"/v1/videos/"+submission.ID+"/content?index=0", nil, nil)
	if err != nil {
		return err
	}
	if contentResp.status < 200 || contentResp.status >= 300 {
		return decodeWireError(protocolOpenAI, contentResp)
	}
	if !strings.Contains(contentResp.contentType, "video/") {
		return fmt.Errorf("video content type %q, want video/*", contentResp.contentType)
	}
	if len(contentResp.body) < 8 || string(contentResp.body[4:8]) != "ftyp" {
		return fmt.Errorf("video bytes without ftyp magic")
	}
	return nil
}

func checkEndpointGateTranscribe(client *httpClient, cfg configuration, chatModel string) error {
	resp, err := client.postMultipart(cfg.adminURL+"/v1/audio/transcriptions", nil, map[string]string{
		"model": chatModel, "response_format": "json",
	}, "file", "e2e.wav", synthesizeWAV())
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.code == "endpoint_not_supported" {
			return nil
		}
		return wire
	}
	return fmt.Errorf("transcribe on chat-only model must not succeed")
}

func checkEndpointGateVideo(client *httpClient, cfg configuration, chatModel string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/videos", nil, map[string]any{
		"model": chatModel, "prompt": "a cat",
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.code == "endpoint_not_supported" {
			return nil
		}
		return wire
	}
	return fmt.Errorf("video submit on chat-only model must not succeed")
}

func checkStreamGate(client *httpClient, cfg configuration, model string) error {
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, chatBody(model, true))
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.code == "endpoint_not_supported" {
			return nil
		}
		return wire
	}
	return fmt.Errorf("stream to a model whose card says it cannot stream must not succeed")
}

// checkMessageCapGate sends one message more than the card allows. The
// router rejects it before the plugin runs, so no upstream answers.
func checkMessageCapGate(client *httpClient, cfg configuration, model string, messageCap int64) error {
	messages := make([]any, 0, messageCap+1)
	for i := int64(0); i <= messageCap; i++ {
		messages = append(messages, map[string]any{"role": "user", "content": "Reply with: ok"})
	}
	resp, err := client.doJSON(http.MethodPost, cfg.adminURL+"/v1/chat/completions", nil, map[string]any{
		"model": model, "messages": messages, "max_tokens": 64,
	})
	if err != nil {
		return err
	}
	if resp.status < 200 || resp.status >= 300 {
		wire := decodeWireError(protocolOpenAI, resp)
		if wire.normalizedCode() == "invalid_request_error" {
			return nil
		}
		return wire
	}
	return fmt.Errorf("%d messages to a model capped at %d must not succeed", messageCap+1, messageCap)
}

func jsonStringPretty(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
