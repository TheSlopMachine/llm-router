package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const maxCapturedBodyBytes = 4 << 20

type capturedToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type wireExchange struct {
	Index            int
	Phase            string
	Timestamp        time.Time
	Method           string
	Path             string
	Protocol         string
	Model            string
	Stream           bool
	ToolCount        int
	CustomToolCount  int
	ToolNames        []string
	CustomToolNames  []string
	MessageCount     int
	InlineSystem     bool
	AdditionalTools  int
	UserImages       int
	ToolResultImgs   int
	ReasoningSummary string
	StatusCode       int
	ContentType      string
	TTFBMS           int64
	DurationMS       int64
	FinishReason     string
	StreamComplete   bool
	StreamMalformed  bool
	EmittedTools     []capturedToolCall
	InputTokens      int64
	OutputTokens     int64
	HasUsage         bool
	ErrorSummary     string
	RequestExcerpt   string
	ResponseExcerpt  string
	TransportError   string
}

type captureProxy struct {
	target   *url.URL
	listener net.Listener
	server   *http.Server

	mu        sync.Mutex
	inFlight  sync.WaitGroup
	phase     string
	exchanges []wireExchange
}

func startCaptureProxy(targetBaseURL string) (*captureProxy, error) {
	parsed, err := url.Parse(strings.TrimSuffix(targetBaseURL, "/"))
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	proxy := &captureProxy{
		target:   parsed,
		listener: listener,
		phase:    "init",
	}
	reverse := httputil.NewSingleHostReverseProxy(parsed)
	reverse.FlushInterval = -1
	baseDirector := reverse.Director
	reverse.Director = func(request *http.Request) {
		baseDirector(request)
		request.Host = parsed.Host
	}
	proxy.server = &http.Server{
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			proxy.serve(reverse, writer, request)
		}),
	}
	go func() {
		_ = proxy.server.Serve(listener)
	}()
	return proxy, nil
}

func (p *captureProxy) Address() string {
	return p.listener.Addr().String()
}

func (p *captureProxy) SetPhase(phase string) {
	p.mu.Lock()
	p.phase = phase
	p.mu.Unlock()
}

func (p *captureProxy) Snapshot() []wireExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := make([]wireExchange, len(p.exchanges))
	copy(copied, p.exchanges)
	return copied
}

func (p *captureProxy) WaitIdle(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		p.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (p *captureProxy) Close() {
	if p == nil {
		return
	}
	_ = p.server.Close()
	_ = p.listener.Close()
}

type recordingWriter struct {
	http.ResponseWriter
	started       time.Time
	statusCode    int
	wroteHeader   bool
	firstByteSeen bool
	ttfb          time.Duration
	body          bytes.Buffer
	truncated     bool
}

func (w *recordingWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.statusCode = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recordingWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if !w.firstByteSeen && len(data) > 0 {
		w.firstByteSeen = true
		w.ttfb = time.Since(w.started)
	}
	remaining := maxCapturedBodyBytes - w.body.Len()
	if remaining > 0 {
		if len(data) > remaining {
			w.body.Write(data[:remaining])
			w.truncated = true
		} else {
			w.body.Write(data)
		}
	} else {
		w.truncated = true
	}
	return w.ResponseWriter.Write(data)
}

func (w *recordingWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (p *captureProxy) serve(reverse *httputil.ReverseProxy, writer http.ResponseWriter, request *http.Request) {
	p.inFlight.Add(1)
	defer p.inFlight.Done()
	started := time.Now()
	p.mu.Lock()
	phase := p.phase
	p.mu.Unlock()

	var requestBody []byte
	if request.Body != nil {
		requestBody, _ = io.ReadAll(io.LimitReader(request.Body, maxCapturedBodyBytes))
		request.Body.Close()
		request.Body = io.NopCloser(bytes.NewReader(requestBody))
		request.ContentLength = int64(len(requestBody))
	}

	record := wireExchange{
		Phase:     phase,
		Timestamp: started.UTC(),
		Method:    request.Method,
		Path:      request.URL.Path,
		Protocol:  detectProtocol(request.URL.Path),
	}
	parseWireRequest(&record, requestBody)
	record.RequestExcerpt = redactAndTrim(requestBody, 4000)

	recorder := &recordingWriter{
		ResponseWriter: writer,
		started:        started,
		statusCode:     http.StatusOK,
	}
	reverse.ServeHTTP(recorder, request)

	record.DurationMS = time.Since(started).Milliseconds()
	record.TTFBMS = recorder.ttfb.Milliseconds()
	record.StatusCode = recorder.statusCode
	record.ContentType = recorder.Header().Get("Content-Type")
	responseBody := recorder.body.Bytes()
	parseWireResponse(&record, responseBody)
	record.ResponseExcerpt = redactAndTrim(responseBody, 4000)

	p.mu.Lock()
	record.Index = len(p.exchanges) + 1
	p.exchanges = append(p.exchanges, record)
	p.mu.Unlock()
}

func detectProtocol(path string) string {
	switch {
	case strings.Contains(path, "/responses"):
		return "openai-responses"
	case strings.Contains(path, "/chat/completions"):
		return "openai-chat"
	case strings.Contains(path, "/messages"):
		return "anthropic-messages"
	case strings.Contains(path, ":generateContent"), strings.Contains(path, ":streamGenerateContent"), strings.Contains(path, "/models/"):
		return "gemini"
	default:
		return "other"
	}
}

func parseWireRequest(record *wireExchange, body []byte) {
	if len(body) == 0 {
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return
	}
	if model, ok := payload["model"].(string); ok {
		record.Model = model
	}
	if record.Model == "" && record.Protocol == "gemini" {
		// Extract model from /v1beta/models/<provider>/<model>:streamGenerateContent.
		if _, after, found := strings.Cut(record.Path, "/models/"); found {
			modelPart, _, _ := strings.Cut(after, ":")
			record.Model = modelPart
		}
	}
	if stream, ok := payload["stream"].(bool); ok {
		record.Stream = stream
	}
	if strings.Contains(record.Path, ":streamGenerateContent") {
		record.Stream = true
	}

	switch record.Protocol {
	case "openai-chat":
		parseOpenAIChatRequest(record, payload)
	case "openai-responses":
		parseOpenAIResponsesRequest(record, payload)
	case "anthropic-messages":
		parseAnthropicRequest(record, payload)
	case "gemini":
		parseGeminiRequest(record, payload)
	}
}

func parseOpenAIChatRequest(record *wireExchange, payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			toolType, _ := obj["type"].(string)
			name := ""
			if fn, ok := obj["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = obj["name"].(string)
			}
			if toolType == "custom" {
				record.CustomToolCount++
				if name != "" {
					record.CustomToolNames = append(record.CustomToolNames, name)
				}
			}
			record.ToolCount++
			if name != "" {
				record.ToolNames = append(record.ToolNames, name)
			}
		}
	}

	if messages, ok := payload["messages"].([]any); ok {
		record.MessageCount = len(messages)
		for i, item := range messages {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			if i > 0 && (role == "system" || role == "developer") {
				record.InlineSystem = true
			}
			images := countImagesInAny(msg["content"])
			if role == "tool" {
				record.ToolResultImgs += images
			} else {
				record.UserImages += images
			}
		}
	}

	var reasoning []string
	if effort, ok := payload["reasoning_effort"].(string); ok && effort != "" {
		reasoning = append(reasoning, "reasoning_effort="+effort)
	}
	if obj, ok := payload["reasoning"].(map[string]any); ok {
		if raw, err := json.Marshal(obj); err == nil {
			reasoning = append(reasoning, "reasoning="+string(raw))
		}
	}
	record.ReasoningSummary = strings.Join(reasoning, " ")
}

func parseOpenAIResponsesRequest(record *wireExchange, payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			toolType, _ := obj["type"].(string)
			name, _ := obj["name"].(string)
			if name == "" {
				if fn, ok := obj["function"].(map[string]any); ok {
					name, _ = fn["name"].(string)
				}
			}
			if toolType == "custom" {
				record.CustomToolCount++
				if name != "" {
					record.CustomToolNames = append(record.CustomToolNames, name)
				}
			}
			record.ToolCount++
			if name != "" {
				record.ToolNames = append(record.ToolNames, name)
			}
		}
	}

	if input, ok := payload["input"].([]any); ok {
		record.MessageCount = len(input)
		for i, item := range input {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			entryType, _ := entry["type"].(string)
			role, _ := entry["role"].(string)
			if i > 0 && (role == "system" || role == "developer") {
				record.InlineSystem = true
			}
			if entryType == "additional_tools" {
				if tools, ok := entry["tools"].([]any); ok {
					record.AdditionalTools += len(tools)
				}
			}
			if entryType == "function_call_output" || entryType == "custom_tool_call_output" {
				record.ToolResultImgs += countImagesInAny(entry["output"])
			} else {
				record.UserImages += countImagesInAny(entry["content"])
			}
		}
	} else if _, ok := payload["input"].(string); ok {
		record.MessageCount = 1
	}

	if obj, ok := payload["reasoning"].(map[string]any); ok {
		if raw, err := json.Marshal(obj); err == nil {
			record.ReasoningSummary = "reasoning=" + string(raw)
		}
	}
}

func parseAnthropicRequest(record *wireExchange, payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := obj["name"].(string)
			record.ToolCount++
			if name != "" {
				record.ToolNames = append(record.ToolNames, name)
			}
		}
	}
	if messages, ok := payload["messages"].([]any); ok {
		record.MessageCount = len(messages)
		for i, item := range messages {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			if role == "system" && i >= 0 {
				record.InlineSystem = true
			}
			if blocks, ok := msg["content"].([]any); ok {
				for _, block := range blocks {
					b, ok := block.(map[string]any)
					if !ok {
						continue
					}
					switch b["type"] {
					case "image":
						record.UserImages++
					case "tool_result":
						record.ToolResultImgs += countImagesInAny(b["content"])
					}
				}
			}
		}
	}
	var reasoning []string
	if thinking, ok := payload["thinking"].(map[string]any); ok {
		if raw, err := json.Marshal(thinking); err == nil {
			reasoning = append(reasoning, "thinking="+string(raw))
		}
	}
	if outputCfg, ok := payload["output_config"].(map[string]any); ok {
		if effort, ok := outputCfg["effort"].(string); ok && effort != "" {
			reasoning = append(reasoning, "effort="+effort)
		}
	}
	record.ReasoningSummary = strings.Join(reasoning, " ")
}

func parseGeminiRequest(record *wireExchange, payload map[string]any) {
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if declarations, ok := obj["functionDeclarations"].([]any); ok {
				for _, decl := range declarations {
					d, ok := decl.(map[string]any)
					if !ok {
						continue
					}
					record.ToolCount++
					if name, ok := d["name"].(string); ok && name != "" {
						record.ToolNames = append(record.ToolNames, name)
					}
				}
			}
		}
	}
	if contents, ok := payload["contents"].([]any); ok {
		record.MessageCount = len(contents)
		for _, item := range contents {
			content, ok := item.(map[string]any)
			if !ok {
				continue
			}
			parts, ok := content["parts"].([]any)
			if !ok {
				continue
			}
			for _, p := range parts {
				part, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if hasInlineImage(part) {
					record.UserImages++
				}
				if fnResp, ok := part["functionResponse"].(map[string]any); ok {
					record.ToolResultImgs += countImagesInAny(fnResp["parts"])
					record.ToolResultImgs += countImagesInAny(fnResp["response"])
				}
			}
		}
	}
	if genCfg, ok := payload["generationConfig"].(map[string]any); ok {
		if thinking, ok := genCfg["thinkingConfig"].(map[string]any); ok {
			if raw, err := json.Marshal(thinking); err == nil {
				record.ReasoningSummary = "thinkingConfig=" + string(raw)
			}
		}
	}
}

func hasInlineImage(obj map[string]any) bool {
	if inline, ok := obj["inlineData"].(map[string]any); ok {
		if mime, ok := inline["mimeType"].(string); ok && strings.HasPrefix(mime, "image/") {
			return true
		}
	}
	if inline, ok := obj["inline_data"].(map[string]any); ok {
		if mime, ok := inline["mime_type"].(string); ok && strings.HasPrefix(mime, "image/") {
			return true
		}
	}
	return false
}

func countImagesInAny(value any) int {
	switch typed := value.(type) {
	case []any:
		count := 0
		for _, item := range typed {
			count += countImagesInAny(item)
		}
		return count
	case map[string]any:
		partType, _ := typed["type"].(string)
		if partType == "image" || partType == "image_url" || partType == "input_image" {
			return 1
		}
		if hasInlineImage(typed) {
			return 1
		}
		count := 0
		for key, child := range typed {
			if key == "content" || key == "parts" || key == "output" {
				count += countImagesInAny(child)
			}
		}
		return count
	default:
		return 0
	}
}

func parseWireResponse(record *wireExchange, body []byte) {
	if len(body) == 0 {
		return
	}
	if record.StatusCode >= 400 {
		record.ErrorSummary = extractErrorSummary(body)
		return
	}
	isSSE := strings.Contains(strings.ToLower(record.ContentType), "text/event-stream") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("event:"))
	if isSSE {
		parseSSEResponse(record, body)
		return
	}
	parseJSONResponse(record, body)
}

func parseJSONResponse(record *wireExchange, body []byte) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return
	}
	if errVal, ok := payload["error"]; ok && errVal != nil {
		record.ErrorSummary = extractErrorSummary(body)
	}
	switch record.Protocol {
	case "openai-chat":
		if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]any); ok {
				if reason, ok := choice["finish_reason"].(string); ok {
					record.FinishReason = reason
				}
				if msg, ok := choice["message"].(map[string]any); ok {
					if calls, ok := msg["tool_calls"].([]any); ok {
						for _, item := range calls {
							if call, ok := item.(map[string]any); ok {
								tc := capturedToolCall{}
								tc.ID, _ = call["id"].(string)
								if fn, ok := call["function"].(map[string]any); ok {
									tc.Name, _ = fn["name"].(string)
									tc.Arguments, _ = fn["arguments"].(string)
								}
								record.EmittedTools = append(record.EmittedTools, tc)
							}
						}
					}
				}
			}
		}
		extractUsage(record, payload["usage"])
	case "openai-responses":
		if status, ok := payload["status"].(string); ok {
			record.FinishReason = status
		}
		if output, ok := payload["output"].([]any); ok {
			for _, item := range output {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				switch obj["type"] {
				case "function_call":
					tc := capturedToolCall{}
					tc.ID, _ = obj["call_id"].(string)
					tc.Name, _ = obj["name"].(string)
					tc.Arguments, _ = obj["arguments"].(string)
					record.EmittedTools = append(record.EmittedTools, tc)
				case "custom_tool_call":
					tc := capturedToolCall{}
					tc.ID, _ = obj["call_id"].(string)
					tc.Name, _ = obj["name"].(string)
					tc.Arguments, _ = obj["input"].(string)
					record.EmittedTools = append(record.EmittedTools, tc)
				}
			}
		}
		extractUsage(record, payload["usage"])
	case "anthropic-messages":
		if stop, ok := payload["stop_reason"].(string); ok {
			record.FinishReason = stop
		}
		if content, ok := payload["content"].([]any); ok {
			for _, item := range content {
				obj, ok := item.(map[string]any)
				if !ok || obj["type"] != "tool_use" {
					continue
				}
				args, _ := json.Marshal(obj["input"])
				id, _ := obj["id"].(string)
				name, _ := obj["name"].(string)
				record.EmittedTools = append(record.EmittedTools, capturedToolCall{
					ID:        id,
					Name:      name,
					Arguments: string(args),
				})
			}
		}
		extractUsage(record, payload["usage"])
	case "gemini":
		if candidates, ok := payload["candidates"].([]any); ok && len(candidates) > 0 {
			if cand, ok := candidates[0].(map[string]any); ok {
				if reason, ok := cand["finishReason"].(string); ok {
					record.FinishReason = reason
				}
				if content, ok := cand["content"].(map[string]any); ok {
					if parts, ok := content["parts"].([]any); ok {
						for _, p := range parts {
							part, ok := p.(map[string]any)
							if !ok {
								continue
							}
							if fc, ok := part["functionCall"].(map[string]any); ok {
								args, _ := json.Marshal(fc["args"])
								name, _ := fc["name"].(string)
								record.EmittedTools = append(record.EmittedTools, capturedToolCall{
									Name:      name,
									Arguments: string(args),
								})
							}
						}
					}
				}
			}
		}
		extractGeminiUsage(record, payload["usageMetadata"])
	}
}

func parseSSEResponse(record *wireExchange, body []byte) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)

	toolIndex := map[int]*capturedToolCall{}
	anthropicTools := map[int]*capturedToolCall{}
	currentEvent := ""

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			currentEvent = ""
			continue
		}
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			currentEvent = strings.TrimSpace(after)
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			record.StreamComplete = true
			continue
		}
		if data == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			record.StreamMalformed = true
			continue
		}
		if errVal, ok := event["error"]; ok && errVal != nil {
			record.ErrorSummary = extractErrorSummary([]byte(data))
		}
		if currentEvent == "error" || event["type"] == "error" || event["type"] == "response.failed" {
			record.ErrorSummary = extractErrorSummary([]byte(data))
		}

		switch record.Protocol {
		case "openai-chat":
			if choices, ok := event["choices"].([]any); ok && len(choices) > 0 {
				if choice, ok := choices[0].(map[string]any); ok {
					if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
						record.FinishReason = reason
						record.StreamComplete = true
					}
					if delta, ok := choice["delta"].(map[string]any); ok {
						if calls, ok := delta["tool_calls"].([]any); ok {
							for _, item := range calls {
								call, ok := item.(map[string]any)
								if !ok {
									continue
								}
								idx := int(numberField(call, "index"))
								entry := toolIndex[idx]
								if entry == nil {
									entry = &capturedToolCall{}
									toolIndex[idx] = entry
								}
								if id, ok := call["id"].(string); ok && id != "" {
									entry.ID = id
								}
								if fn, ok := call["function"].(map[string]any); ok {
									if name, ok := fn["name"].(string); ok && name != "" {
										entry.Name = name
									}
									if args, ok := fn["arguments"].(string); ok {
										entry.Arguments += args
									}
								}
							}
						}
					}
				}
			}
			extractUsage(record, event["usage"])

		case "openai-responses":
			eventType, _ := event["type"].(string)
			switch eventType {
			case "response.completed":
				record.StreamComplete = true
				record.FinishReason = "completed"
				if resp, ok := event["response"].(map[string]any); ok {
					extractUsage(record, resp["usage"])
				}
			case "response.incomplete":
				record.StreamComplete = true
				record.FinishReason = "incomplete"
			case "response.output_item.done":
				if item, ok := event["item"].(map[string]any); ok {
					switch item["type"] {
					case "function_call":
						tc := capturedToolCall{}
						tc.ID, _ = item["call_id"].(string)
						tc.Name, _ = item["name"].(string)
						tc.Arguments, _ = item["arguments"].(string)
						record.EmittedTools = append(record.EmittedTools, tc)
					case "custom_tool_call":
						tc := capturedToolCall{}
						tc.ID, _ = item["call_id"].(string)
						tc.Name, _ = item["name"].(string)
						tc.Arguments, _ = item["input"].(string)
						record.EmittedTools = append(record.EmittedTools, tc)
					}
				}
			}

		case "anthropic-messages":
			eventType, _ := event["type"].(string)
			switch eventType {
			case "message_start":
				if msg, ok := event["message"].(map[string]any); ok {
					extractUsage(record, msg["usage"])
				}
			case "content_block_start":
				idx := int(numberField(event, "index"))
				if block, ok := event["content_block"].(map[string]any); ok && block["type"] == "tool_use" {
					id, _ := block["id"].(string)
					name, _ := block["name"].(string)
					anthropicTools[idx] = &capturedToolCall{ID: id, Name: name}
				}
			case "content_block_delta":
				idx := int(numberField(event, "index"))
				if delta, ok := event["delta"].(map[string]any); ok && delta["type"] == "input_json_delta" {
					if partial, ok := delta["partial_json"].(string); ok {
						if entry := anthropicTools[idx]; entry != nil {
							entry.Arguments += partial
						}
					}
				}
			case "message_delta":
				if delta, ok := event["delta"].(map[string]any); ok {
					if stop, ok := delta["stop_reason"].(string); ok && stop != "" {
						record.FinishReason = stop
					}
				}
				extractUsage(record, event["usage"])
			case "message_stop":
				record.StreamComplete = true
			}

		case "gemini":
			if candidates, ok := event["candidates"].([]any); ok && len(candidates) > 0 {
				if cand, ok := candidates[0].(map[string]any); ok {
					if reason, ok := cand["finishReason"].(string); ok && reason != "" {
						record.FinishReason = reason
						record.StreamComplete = true
					}
					if content, ok := cand["content"].(map[string]any); ok {
						if parts, ok := content["parts"].([]any); ok {
							for _, p := range parts {
								part, ok := p.(map[string]any)
								if !ok {
									continue
								}
								if fc, ok := part["functionCall"].(map[string]any); ok {
									args, _ := json.Marshal(fc["args"])
									name, _ := fc["name"].(string)
									record.EmittedTools = append(record.EmittedTools, capturedToolCall{
										Name:      name,
										Arguments: string(args),
									})
								}
							}
						}
					}
				}
			}
			extractGeminiUsage(record, event["usageMetadata"])
		}
	}

	for i := 0; i < len(toolIndex); i++ {
		if entry := toolIndex[i]; entry != nil {
			record.EmittedTools = append(record.EmittedTools, *entry)
		}
	}
	for i := 0; i < len(anthropicTools); i++ {
		if entry := anthropicTools[i]; entry != nil {
			record.EmittedTools = append(record.EmittedTools, *entry)
		}
	}
}

func numberField(obj map[string]any, key string) int64 {
	if value, ok := obj[key].(float64); ok {
		return int64(value)
	}
	return 0
}

func extractUsage(record *wireExchange, raw any) {
	usage, ok := raw.(map[string]any)
	if !ok {
		return
	}
	input := numberField(usage, "prompt_tokens")
	if input == 0 {
		input = numberField(usage, "input_tokens")
	}
	output := numberField(usage, "completion_tokens")
	if output == 0 {
		output = numberField(usage, "output_tokens")
	}
	if input > 0 {
		record.InputTokens = input
		record.HasUsage = true
	}
	if output > 0 {
		record.OutputTokens = output
		record.HasUsage = true
	}
}

func extractGeminiUsage(record *wireExchange, raw any) {
	usage, ok := raw.(map[string]any)
	if !ok {
		return
	}
	input := numberField(usage, "promptTokenCount")
	output := numberField(usage, "candidatesTokenCount")
	if input > 0 {
		record.InputTokens = input
		record.HasUsage = true
	}
	if output > 0 {
		record.OutputTokens = output
		record.HasUsage = true
	}
}

func extractErrorSummary(body []byte) string {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err == nil {
		if errObj, ok := obj["error"].(map[string]any); ok {
			msg, _ := errObj["message"].(string)
			code, _ := errObj["code"].(string)
			typ, _ := errObj["type"].(string)
			parts := []string{}
			if typ != "" {
				parts = append(parts, typ)
			}
			if code != "" && code != typ {
				parts = append(parts, code)
			}
			if msg != "" {
				parts = append(parts, msg)
			}
			if len(parts) > 0 {
				return trimString(strings.Join(parts, ": "), 320)
			}
		}
		if errText, ok := obj["error"].(string); ok && errText != "" {
			return trimString(errText, 320)
		}
		if msg, ok := obj["message"].(string); ok && msg != "" {
			return trimString(msg, 320)
		}
	}
	return trimString(string(body), 320)
}

var (
	bearerTokenRe = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]+`)
	apiKeyFieldRe = regexp.MustCompile(`(?i)("(?:api_key|apiKey|authorization|x-api-key|x-goog-api-key)"\s*:\s*)"[^"]*"`)
)

func redactAndTrim(raw []byte, limit int) string {
	if len(raw) == 0 {
		return ""
	}
	text := string(raw)
	text = bearerTokenRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = apiKeyFieldRe.ReplaceAllString(text, `$1"[REDACTED]"`)
	if len(text) > limit {
		text = text[:limit] + "\n...[truncated]"
	}
	return text
}

func trimString(text string, limit int) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "..."
}
