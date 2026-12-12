package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type protocol string

const (
	protocolOpenAI    protocol = "openai"
	protocolAnthropic protocol = "anthropic"
	protocolGoogle    protocol = "google"
)

type wireError struct {
	status     int
	protocol   protocol
	code       string
	errorType  string
	rpcStatus  string
	message    string
	retryAfter time.Duration
	rawBody    string
}

func (e *wireError) Error() string {
	tag := e.normalizedCode()
	if tag != "" {
		return fmt.Sprintf("http %d (%s): %s", e.status, tag, e.message)
	}
	return fmt.Sprintf("http %d: %s", e.status, e.message)
}

func (e *wireError) normalizedCode() string {
	if e.code != "" {
		return e.code
	}
	if e.errorType != "" {
		switch e.errorType {
		case "rate_limit_error":
			return "rate_limit"
		case "overloaded_error":
			return "overloaded"
		case "authentication_error":
			return "auth_error"
		case "permission_error":
			return "payment_required"
		case "invalid_request_error":
			return "invalid_request_error"
		case "api_error":
			return "upstream_error"
		}
		return e.errorType
	}
	if e.rpcStatus != "" {
		switch e.rpcStatus {
		case "RESOURCE_EXHAUSTED":
			return "rate_limit"
		case "UNAVAILABLE":
			return "model_unavailable"
		case "UNAUTHENTICATED":
			return "auth_error"
		case "PERMISSION_DENIED":
			return "permission_denied"
		case "NOT_FOUND":
			return "not_found"
		case "INVALID_ARGUMENT":
			return "invalid_request_error"
		case "FAILED_PRECONDITION":
			return "provider_disabled"
		case "DEADLINE_EXCEEDED":
			return "timeout"
		case "INTERNAL":
			return "upstream_error"
		}
		return e.rpcStatus
	}
	return ""
}

// httpClient sends the suite's requests. Each plugin runs on its own copy,
// so the scenario deadline of one plugin never cuts another plugin's
// requests; the copies share one connection pool.
type httpClient struct {
	inner    *http.Client
	deadline time.Time
}

func newHTTPClient(timeout time.Duration) *httpClient {
	return &httpClient{inner: &http.Client{Timeout: timeout}}
}

// scoped returns a copy for one plugin's sequential checks.
func (c *httpClient) scoped() *httpClient {
	return &httpClient{inner: c.inner}
}

// startBudget bounds every request until endBudget to one shared deadline.
func (c *httpClient) startBudget(budget time.Duration) time.Time {
	c.deadline = time.Now().Add(budget)
	return c.deadline
}

func (c *httpClient) endBudget() {
	c.deadline = time.Time{}
}

type httpResponse struct {
	status      int
	contentType string
	headers     http.Header
	body        []byte
}

func (c *httpClient) do(method, targetURL string, headers map[string]string, body io.Reader) (httpResponse, error) {
	ctx := context.Background()
	if !c.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, c.deadline)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return httpResponse{}, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := c.inner.Do(request)
	if err != nil {
		return httpResponse{}, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return httpResponse{}, err
	}
	return httpResponse{
		status:      response.StatusCode,
		contentType: response.Header.Get("Content-Type"),
		headers:     response.Header,
		body:        raw,
	}, nil
}

func (c *httpClient) doJSON(method, targetURL string, headers map[string]string, payload any) (httpResponse, error) {
	var bodyReader io.Reader
	mergedHeaders := cloneHeaders(headers)
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return httpResponse{}, err
		}
		bodyReader = bytes.NewReader(encoded)
		if _, ok := mergedHeaders["Content-Type"]; !ok {
			mergedHeaders["Content-Type"] = "application/json"
		}
	}
	return c.do(method, targetURL, mergedHeaders, bodyReader)
}

func (c *httpClient) doRaw(method, targetURL string, headers map[string]string, raw []byte) (httpResponse, error) {
	return c.do(method, targetURL, headers, bytes.NewReader(raw))
}

func (c *httpClient) postMultipart(targetURL string, headers map[string]string, fields map[string]string, fileField, fileName string, file []byte) (httpResponse, error) {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			return httpResponse{}, err
		}
	}
	fileWriter, err := writer.CreateFormFile(fileField, fileName)
	if err != nil {
		return httpResponse{}, err
	}
	if _, err := fileWriter.Write(file); err != nil {
		return httpResponse{}, err
	}
	if err := writer.Close(); err != nil {
		return httpResponse{}, err
	}
	mergedHeaders := cloneHeaders(headers)
	mergedHeaders["Content-Type"] = writer.FormDataContentType()
	return c.do(http.MethodPost, targetURL, mergedHeaders, &buffer)
}

func cloneHeaders(source map[string]string) map[string]string {
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func decodeWireError(proto protocol, response httpResponse) *wireError {
	result := &wireError{
		status:     response.status,
		protocol:   proto,
		message:    strings.TrimSpace(string(response.body)),
		retryAfter: parseRetryAfter(response.headers.Get("Retry-After")),
		rawBody:    string(response.body),
	}
	var openAIEnvelope struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	var anthropicEnvelope struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	var googleEnvelope struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	switch proto {
	case protocolAnthropic:
		if json.Unmarshal(response.body, &anthropicEnvelope) == nil && anthropicEnvelope.Type == "error" {
			result.errorType = anthropicEnvelope.Error.Type
			if anthropicEnvelope.Error.Message != "" {
				result.message = anthropicEnvelope.Error.Message
			}
			return result
		}
	case protocolGoogle:
		if json.Unmarshal(response.body, &googleEnvelope) == nil && (googleEnvelope.Error.Status != "" || googleEnvelope.Error.Code != 0) {
			result.rpcStatus = googleEnvelope.Error.Status
			if googleEnvelope.Error.Message != "" {
				result.message = googleEnvelope.Error.Message
			}
			return result
		}
	}
	if json.Unmarshal(response.body, &openAIEnvelope) == nil && (openAIEnvelope.Error.Code != "" || openAIEnvelope.Error.Type != "" || openAIEnvelope.Error.Message != "") {
		result.code = openAIEnvelope.Error.Code
		result.errorType = openAIEnvelope.Error.Type
		if openAIEnvelope.Error.Message != "" {
			result.message = openAIEnvelope.Error.Message
		}
	}
	return result
}

func parseRetryAfter(header string) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	seconds, err := strconv.Atoi(header)
	if err != nil || seconds <= 0 {
		return 0
	}
	if seconds > 5 {
		seconds = 5
	}
	return time.Duration(seconds) * time.Second
}

func requireOK(proto protocol, response httpResponse, output any) error {
	if response.status < 200 || response.status >= 300 {
		return decodeWireError(proto, response)
	}
	if output == nil {
		return nil
	}
	if err := json.Unmarshal(response.body, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

type sseFrame struct {
	event string
	data  string
}

func parseSSEFrames(raw []byte) ([]sseFrame, error) {
	var frames []sseFrame
	var current sseFrame
	var dataLines []string
	flush := func() {
		if current.event == "" && len(dataLines) == 0 {
			return
		}
		current.data = strings.Join(dataLines, "\n")
		frames = append(frames, current)
		current = sseFrame{}
		dataLines = nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			current.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		default:
			return nil, fmt.Errorf("non-SSE line %q", line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	flush()
	return frames, nil
}
