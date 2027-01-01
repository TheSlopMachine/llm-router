package luaplugin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// HandlerMeta carries the identity of one request into a handler call.
type HandlerMeta struct {
	ProviderID     string
	TypeKey        string
	Model          models.ModelId
	ProviderConfig map[string]any
	// AllowedCredentials is the token allow-list. Nil means unrestricted.
	AllowedCredentials []string
	// Traffic marks a client request: its failures queue background
	// credential tests.
	Traffic bool
	TokenID string
	// Origin is "local" or "network".
	Origin string
	// Record receives what a served request used.
	Record func(RequestRecord)
}

// ErrEndpointNotSupported answers a handler the provider does not declare.
// It is the router-wide sentinel, so every caller renders
// endpoint_not_supported.
var ErrEndpointNotSupported = apierrors.ErrEndpointNotSupported

// chatFields are the canonical chat request fields. Every other client
// field arrives under request.extra.
var chatFields = map[string]bool{
	"model": true, "messages": true, "tools": true, "tool_choice": true, "parallel_tool_calls": true,
	"max_tokens": true, "max_completion_tokens": true, "temperature": true, "top_p": true, "n": true,
	"stop": true, "seed": true, "frequency_penalty": true, "presence_penalty": true, "logprobs": true,
	"top_logprobs": true, "response_format": true, "user": true, "service_tier": true,
	"reasoning_effort": true, "verbosity": true, "stream_options": true, "prompt_cache_key": true, "stream": true,
}

// droppedChatFields are aliases the router folds or accepts and ignores.
var droppedChatFields = map[string]bool{
	"random_seed": true, "options": true, "format": true, "think": true, "keep_alive": true,
	"reasoning": true, "session_id": true, "guardrails": true,
}

func toMap(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(encoded, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// chatRequestValue builds the clean chat request of a handler.
func chatRequestValue(request *models.ChatCompletionRequest, stream bool) (map[string]any, error) {
	normalized := *request
	normalized.NormalizeAliases()
	raw, err := toMap(&normalized)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	extra := map[string]any{}
	for key, value := range raw {
		switch {
		case chatFields[key]:
			result[key] = value
		case droppedChatFields[key]:
		default:
			extra[key] = value
		}
	}
	if normalized.Reasoning != nil && normalized.Reasoning.MaxTokens != nil {
		extra["reasoning"] = map[string]any{"max_tokens": *normalized.Reasoning.MaxTokens}
	}
	result["model"] = request.Model.Name()
	result["stream"] = stream
	if len(extra) > 0 {
		result["extra"] = extra
	}
	return result, nil
}

// prefixCacheKey hashes the conversation root into a stable partition key:
// appends keep the root, so every turn of one conversation shares it.
func prefixCacheKey(request *models.ChatCompletionRequest) string {
	names := make([]string, 0, len(request.Tools))
	for _, tool := range request.Tools {
		name := tool.Name
		if tool.Function != nil && tool.Function.Name != "" {
			name = tool.Function.Name
		}
		if name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var first any
	if len(request.Messages) > 0 {
		first = request.Messages[0]
	}
	raw, err := json.Marshal(map[string]any{"model": request.Model.String(), "first": first, "tools": names})
	if err != nil {
		raw = []byte(request.Model.String())
	}
	sum := sha256.Sum256(raw)
	return "pck_" + hex.EncodeToString(sum[:16])
}

func sessionOf(ctx context.Context, request *models.ChatCompletionRequest) *Session {
	session := &Session{CacheKey: prefixCacheKey(request)}
	if current := dialogue.SessionFromContext(ctx); current != nil {
		session.ID = current.ID()
	}
	return session
}

func (meta HandlerMeta) route(handler, family string) *Route {
	origin := meta.Origin
	if origin == "" {
		origin = "local"
	}
	return &Route{ModelID: meta.Model.String(), Family: family, Handler: handler, TokenID: meta.TokenID, Origin: origin}
}

// requestSpec builds the call of one request handler.
func (s *Service) requestSpec(ctx context.Context, meta HandlerMeta, handler, family string) (callSpec, error) {
	pluginRecord, provider, err := s.ProviderDescriptor(meta.TypeKey)
	if err != nil {
		return callSpec{}, err
	}
	if !provider.Serves(handler) {
		return callSpec{}, fmt.Errorf("provider %q, handler %s: %w", meta.TypeKey, handler, ErrEndpointNotSupported)
	}
	instance, err := s.instanceFor(ctx, meta.ProviderID, meta.TypeKey, meta.ProviderConfig)
	if err != nil {
		return callSpec{}, err
	}
	// A provider whose data migrations run or failed serves nothing: its
	// credentials may still hold the old data shape.
	if instance != nil && instance.Migrating {
		return callSpec{}, &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeUnavailable,
			Message: fmt.Sprintf("provider %q is migrating its data", instance.ID)}
	}
	return callSpec{
		ctx: ctx, record: pluginRecord, providerKey: meta.TypeKey, instance: instance, kind: kindRequest,
		timeout: requestTimeout, route: meta.route(handler, family), allowed: meta.AllowedCredentials,
		restricted: meta.AllowedCredentials != nil, label: handler,
	}, nil
}

// keyCannotCause lists the error codes a credential never causes.
var keyCannotCause = map[string]bool{
	luaerror.CodeInvalidRequest: true, luaerror.CodeContextLength: true, luaerror.CodeModelNotFound: true,
	luaerror.CodeCancelled: true,
}

// afterRequest queues background tests and catalog updates after a failed
// request.
func (s *Service) afterRequest(meta HandlerMeta, used []string, started bool, err error) {
	if err == nil {
		return
	}
	var pluginError *PluginError
	if errors.As(err, &pluginError) && pluginError.Err.Code == luaerror.CodeModelNotFound {
		s.wiringMu.RLock()
		missing := s.modelMissing
		s.wiringMu.RUnlock()
		if missing != nil {
			missing(meta.ProviderID, meta.Model.Name())
		}
		return
	}
	if !meta.Traffic || started || errors.Is(err, context.Canceled) || errors.Is(err, ErrEndpointNotSupported) {
		return
	}
	if pluginError != nil && keyCannotCause[pluginError.Err.Code] {
		return
	}
	s.wiringMu.RLock()
	trigger := s.healthTrigger
	s.wiringMu.RUnlock()
	if trigger == nil {
		return
	}
	pluginRecord, err := s.Lookup(meta.TypeKey)
	if err != nil {
		return
	}
	for _, id := range used {
		trigger.SuspectFailed(pluginRecord.ID, meta.TypeKey, id)
	}
}

// SetModelMissing wires the catalog update after errors.model_not_found.
func (s *Service) SetModelMissing(missing func(providerID, model string)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.modelMissing = missing
}

// SetOnCredentialsReset wires cache and model-check cleanup after credentials
// are created or replaced through a plugin view or job.
func (s *Service) SetOnCredentialsReset(hook func(ctx context.Context, providerID string, credentialIDs []string, perCredential bool)) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	s.credentialsReset = hook
}

func usedCredentials(inv *invocation) []string {
	used := make([]string, 0, len(inv.used))
	for id := range inv.used {
		used = append(used, id)
	}
	sort.Strings(used)
	return used
}

// textCall runs chat or responses with a reply writer.
func (s *Service) textCall(ctx context.Context, meta HandlerMeta, request *models.ChatCompletionRequest, responsesRequest *models.ResponseRequest, out io.Writer) (*models.ChatCompletionResponse, error) {
	_, provider, err := s.ProviderDescriptor(meta.TypeKey)
	if err != nil {
		return nil, err
	}
	handler := HandlerChat
	if responsesRequest != nil {
		handler = HandlerResponses
	}
	if !provider.Serves(handler) {
		switch {
		case handler == HandlerChat && provider.Serves(HandlerResponses):
			handler = HandlerResponses
		case handler == HandlerResponses && provider.Serves(HandlerChat):
			chatRequest, err := responsesRequest.ToChat()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", err.Error(), apierrors.ErrInvalidInput)
			}
			chatRequest.Stream = out != nil
			return s.textCall(ctx, meta, chatRequest, nil, out)
		default:
			return nil, fmt.Errorf("provider %q, text: %w", meta.TypeKey, ErrEndpointNotSupported)
		}
	}
	spec, err := s.requestSpec(ctx, meta, handler, "chat")
	if err != nil {
		return nil, err
	}
	stream := out != nil
	var body map[string]any
	if request != nil {
		spec.session = sessionOf(ctx, request)
		if handler == HandlerChat {
			body, err = chatRequestValue(request, stream)
		} else {
			body, err = responsesFromChat(request, stream)
		}
	} else {
		body, err = responsesRequestValue(responsesRequest, stream)
		root := sha256.Sum256([]byte(responsesRequest.Model.String() + "\x00" + responsesRequest.Instructions))
		spec.session = &Session{CacheKey: "pck_" + hex.EncodeToString(root[:16])}
		if current := dialogue.SessionFromContext(ctx); current != nil {
			spec.session.ID = current.ID()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	writer := newReplyWriter(handler, "chatcmpl-"+randomID("")[:24], meta.Model.String(), out, time.Now())
	spec.reply = writer
	var used []string
	var record RequestRecord
	err = s.run(spec, func(inv *invocation) error {
		defer func() { used, record = usedCredentials(inv), inv.requestRecord(writer.record()) }()
		_, _, _, recorder := inv.service.wiring()
		if recorder != nil {
			writer.convert = func(amount float64, from string) (float64, bool) {
				converted, err := recorder.Convert(amount, from, "USD")
				return converted, err == nil
			}
		}
		replyValue := (&replyHandle{writer: writer, inv: inv}).value(inv.sb.L)
		var requestValue lua.LValue
		if inv.provider != nil && inv.provider.Media == "handles" {
			var convertErr error
			if handler == HandlerChat {
				convertErr = inv.convertChatMediaToBlobs(body)
			} else {
				convertErr = inv.convertResponsesMediaToBlobs(body)
			}
			if convertErr != nil {
				return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, convertErr.Error())}
			}
			requestValue = inv.pushWithBlobs(body)
		} else {
			requestValue = inv.push(body)
		}
		_, err := inv.callFunction(inv.functions.handlers[handler], 0, inv.ctxValue(), requestValue, replyValue)
		if err != nil {
			return err
		}
		return writer.err
	})
	s.afterRequest(meta, used, writer.started(), err)
	if err != nil {
		if meta.Record != nil && (record.CredentialID != "" || record.Exit != "") {
			meta.Record(record)
		}
		return nil, err
	}
	if err := writer.close(); err != nil {
		return nil, err
	}
	if meta.Record != nil {
		meta.Record(record)
	}
	if out != nil {
		return nil, nil
	}
	return writer.response()
}

// Complete serves a unary chat request.
func (s *Service) Complete(ctx context.Context, meta HandlerMeta, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
	return s.textCall(ctx, meta, request, nil, nil)
}

// CompleteStream serves a streamed chat request: OpenAI chunks on w.
func (s *Service) CompleteStream(ctx context.Context, meta HandlerMeta, request *models.ChatCompletionRequest, w io.Writer) error {
	_, err := s.textCall(ctx, meta, request, nil, w)
	return err
}

// Respond serves a /v1/responses request through a responses handler, or
// through chat when the provider has none. The answer comes back as chat.
func (s *Service) Respond(ctx context.Context, meta HandlerMeta, request *models.ResponseRequest) (*models.ChatCompletionResponse, error) {
	return s.textCall(ctx, meta, nil, request, nil)
}

func responsesRequestValue(request *models.ResponseRequest, stream bool) (map[string]any, error) {
	raw, err := toMap(request)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	extra := map[string]any{}
	known := map[string]bool{
		"input": true, "instructions": true, "tools": true, "tool_choice": true, "reasoning": true, "text": true,
		"max_output_tokens": true, "temperature": true, "top_p": true, "store": true, "include": true,
		"metadata": true, "previous_response_id": true, "user": true,
	}
	for key, value := range raw {
		switch {
		case key == "model" || key == "stream" || key == "conversation":
		case known[key]:
			result[key] = value
		default:
			extra[key] = value
		}
	}
	if input, ok := result["input"].(string); ok {
		result["input"] = []any{map[string]any{"type": "message", "role": "user", "content": input}}
	}
	if request.ReasoningEffort != nil {
		reasoning, _ := result["reasoning"].(map[string]any)
		if reasoning == nil {
			reasoning = map[string]any{}
		}
		if _, set := reasoning["effort"]; !set {
			reasoning["effort"] = *request.ReasoningEffort
		}
		result["reasoning"] = reasoning
		delete(extra, "reasoning_effort")
	}
	result["model"] = request.Model.Name()
	result["stream"] = stream
	if len(extra) > 0 {
		result["extra"] = extra
	}
	return result, nil
}

// responsesFromChat turns a chat request into a Responses request for a
// provider that serves responses only.
func responsesFromChat(request *models.ChatCompletionRequest, stream bool) (map[string]any, error) {
	chat, err := chatRequestValue(request, stream)
	if err != nil {
		return nil, err
	}
	input := []any{}
	instructions := []string{}
	messages, _ := chat["messages"].([]any)
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		role, _ := message["role"].(string)
		switch role {
		case "system", "developer":
			if text, ok := message["content"].(string); ok {
				instructions = append(instructions, text)
				continue
			}
			input = append(input, map[string]any{"type": "message", "role": "developer", "content": responsesContent(message["content"], "input_text")})
		case "tool":
			output, _ := message["content"].(string)
			if output == "" {
				encoded, _ := json.Marshal(message["content"])
				output = string(encoded)
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": message["tool_call_id"], "output": output})
		case "assistant":
			if content := responsesContent(message["content"], "output_text"); len(content) > 0 {
				input = append(input, map[string]any{"type": "message", "role": "assistant", "content": content})
			}
			calls, _ := message["tool_calls"].([]any)
			for _, rawCall := range calls {
				call, _ := rawCall.(map[string]any)
				function, _ := call["function"].(map[string]any)
				input = append(input, map[string]any{"type": "function_call", "call_id": call["id"], "name": function["name"], "arguments": function["arguments"]})
			}
		default:
			input = append(input, map[string]any{"type": "message", "role": "user", "content": responsesContent(message["content"], "input_text")})
		}
	}
	result := map[string]any{"model": chat["model"], "input": input, "stream": stream}
	if len(instructions) > 0 {
		result["instructions"] = strings.Join(instructions, "\n\n")
	}
	if tools, ok := chat["tools"].([]any); ok {
		converted := []any{}
		for _, rawTool := range tools {
			tool, _ := rawTool.(map[string]any)
			function, _ := tool["function"].(map[string]any)
			if function == nil {
				continue
			}
			converted = append(converted, map[string]any{"type": "function", "name": function["name"], "description": function["description"], "parameters": function["parameters"], "strict": function["strict"]})
		}
		result["tools"] = converted
	}
	if choice, ok := chat["tool_choice"]; ok {
		if object, isObject := choice.(map[string]any); isObject {
			if function, ok := object["function"].(map[string]any); ok {
				choice = map[string]any{"type": "function", "name": function["name"]}
			}
		}
		result["tool_choice"] = choice
	}
	for _, field := range []string{"temperature", "top_p", "user", "metadata"} {
		if value, ok := chat[field]; ok {
			result[field] = value
		}
	}
	if limit, ok := chat["max_completion_tokens"]; ok {
		result["max_output_tokens"] = limit
	} else if limit, ok := chat["max_tokens"]; ok {
		result["max_output_tokens"] = limit
	}
	if effort, ok := chat["reasoning_effort"]; ok {
		result["reasoning"] = map[string]any{"effort": effort}
	}
	if format, ok := chat["response_format"].(map[string]any); ok {
		result["text"] = map[string]any{"format": responsesFormat(format)}
	}
	return result, nil
}

func responsesFormat(format map[string]any) map[string]any {
	if format["type"] == "json_schema" {
		schema, _ := format["json_schema"].(map[string]any)
		converted := map[string]any{"type": "json_schema"}
		for key, value := range schema {
			converted[key] = value
		}
		return converted
	}
	return format
}

func responsesContent(content any, textType string) []any {
	switch typed := content.(type) {
	case string:
		if typed == "" {
			return nil
		}
		return []any{map[string]any{"type": textType, "text": typed}}
	case []any:
		parts := []any{}
		for _, rawPart := range typed {
			part, _ := rawPart.(map[string]any)
			switch part["type"] {
			case "text":
				parts = append(parts, map[string]any{"type": textType, "text": part["text"]})
			case "image_url":
				image, _ := part["image_url"].(map[string]any)
				parts = append(parts, map[string]any{"type": "input_image", "image_url": image["url"], "detail": image["detail"]})
			case "video_url":
				video, _ := part["video_url"].(map[string]any)
				parts = append(parts, map[string]any{"type": "input_video", "video_url": video["url"]})
			case "file":
				file, _ := part["file"].(map[string]any)
				parts = append(parts, map[string]any{"type": "input_file", "file_data": file["file_data"], "filename": file["filename"]})
			case "input_audio":
				audio, _ := part["input_audio"].(map[string]any)
				parts = append(parts, map[string]any{"type": "input_audio", "input_audio": audio})
			}
		}
		return parts
	}
	return nil
}

// mediaCall runs one media handler and returns its result table as Go.
func (s *Service) mediaCall(ctx context.Context, meta HandlerMeta, handler, family string, body map[string]any, read func(inv *invocation, result lua.LValue) error) error {
	spec, err := s.requestSpec(ctx, meta, handler, family)
	if err != nil {
		return err
	}
	return s.recordedCall(meta, spec, func(inv *invocation) error {
		results, err := inv.callFunction(inv.functions.handlers[handler], 1, inv.ctxValue(), inv.push(body))
		if err != nil {
			return err
		}
		if err := read(inv, results[0]); err != nil {
			return &crashError{cause: handler + " returns an invalid result: " + err.Error(), closeState: false}
		}
		return nil
	})
}

// recordedCall runs a call without a reply writer and reports what it used.
func (s *Service) recordedCall(meta HandlerMeta, spec callSpec, call func(inv *invocation) error) error {
	var used []string
	var record RequestRecord
	err := s.run(spec, func(inv *invocation) error {
		defer func() { used, record = usedCredentials(inv), inv.requestRecord(inv.media.ReplyRecord) }()
		return call(inv)
	})
	s.afterRequest(meta, used, false, err)
	if meta.Record != nil && (err == nil || record.CredentialID != "" || record.Exit != "") {
		meta.Record(record)
	}
	return err
}

// Embed serves /v1/embeddings.
func (s *Service) Embed(ctx context.Context, meta HandlerMeta, request *models.EmbeddingsRequest) (*models.EmbeddingsResponse, error) {
	body := map[string]any{"model": request.Model.Name(), "input": request.Input}
	if request.EncodingFormat != "" {
		body["encoding_format"] = request.EncodingFormat
	}
	if request.Dimensions > 0 {
		body["dimensions"] = request.Dimensions
	}
	var response *models.EmbeddingsResponse
	err := s.mediaCall(ctx, meta, HandlerEmbeddings, "embeddings", body, func(inv *invocation, result lua.LValue) error {
		var decoded struct {
			Vectors [][]float64 `json:"vectors"`
			Usage   *struct {
				InputTokens int      `json:"input_tokens"`
				Cost        *float64 `json:"cost"`
			} `json:"usage"`
		}
		if err := decodeLuaJSON(result, &decoded); err != nil {
			return err
		}
		if len(decoded.Vectors) != len(request.Input) {
			return fmt.Errorf("%d vectors for %d inputs", len(decoded.Vectors), len(request.Input))
		}
		response = &models.EmbeddingsResponse{Model: meta.Model.String(), Data: make([]models.Embedding, len(decoded.Vectors))}
		for index, vector := range decoded.Vectors {
			if len(vector) == 0 {
				return fmt.Errorf("vector %d is empty", index+1)
			}
			response.Data[index] = models.Embedding{Index: index, Object: "embedding", Values: vector}
		}
		if decoded.Usage != nil {
			response.Usage = &models.EmbeddingsUsage{PromptTokens: decoded.Usage.InputTokens, TotalTokens: decoded.Usage.InputTokens}
			inv.media.Usage = &models.ChatCompletionUsage{PromptTokens: decoded.Usage.InputTokens, TotalTokens: decoded.Usage.InputTokens}
			if decoded.Usage.Cost != nil {
				inv.media.Cost = &ReportedCost{Amount: *decoded.Usage.Cost, Currency: "USD"}
			}
		}
		return nil
	})
	return response, err
}

// Transcribe serves /v1/audio/transcriptions and translations.
func (s *Service) Transcribe(ctx context.Context, meta HandlerMeta, request *models.TranscriptionRequest) (*models.TranscriptionResponse, error) {
	task := request.Task
	if task == "" {
		task = "transcribe"
	}
	family := "transcriptions"
	if task == "translate" {
		family = "translations"
	}
	body := map[string]any{
		"model": request.Model.Name(), "task": task, "file_name": request.FileName,
		"content_type":   request.ContentType,
		"needs_segments": request.ResponseFormat == "srt" || request.ResponseFormat == "vtt" || request.ResponseFormat == "verbose_json",
	}
	if _, provider, lookupErr := s.ProviderDescriptor(meta.TypeKey); lookupErr == nil && provider.Media == "handles" {
		// Defer storing into inv.blobScope inside mediaCall.
	} else {
		body["file"] = string(request.File)
	}
	if request.Language != "" {
		body["language"] = request.Language
	}
	if request.Prompt != "" {
		body["prompt"] = request.Prompt
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if len(request.TimestampGranularities) > 0 {
		body["timestamp_granularities"] = request.TimestampGranularities
	}
	var response *models.TranscriptionResponse
	spec, err := s.requestSpec(ctx, meta, HandlerTranscriptions, family)
	if err != nil {
		return nil, err
	}
	err = s.recordedCall(meta, spec, func(inv *invocation) error {
		var requestValue lua.LValue
		if inv.provider != nil && inv.provider.Media == "handles" {
			scope, scopeErr := inv.ensureBlobScope()
			if scopeErr != nil {
				return scopeErr
			}
			blob, putErr := scope.PutBytes(request.File, blobstore.PutOptions{MIME: request.ContentType, Filename: request.FileName, MaxBytes: inv.effectiveMaxUploadBytes()})
			if putErr != nil {
				return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, putErr.Error())}
			}
			body["file_blob"] = &blobHandle{blob: blob}
			requestValue = inv.pushWithBlobs(body)
		} else {
			requestValue = inv.push(body)
		}
		results, callErr := inv.callFunction(inv.functions.handlers[HandlerTranscriptions], 1, inv.ctxValue(), requestValue)
		if callErr != nil {
			return callErr
		}
		var decoded models.TranscriptionResponse
		if decodeErr := decodeLuaJSON(results[0], &decoded); decodeErr != nil {
			return &crashError{cause: HandlerTranscriptions + " returns an invalid result: " + decodeErr.Error(), closeState: false}
		}
		if task == "translate" {
			decoded.Task = &task
		}
		response = &decoded
		inv.media.Seconds = decoded.Duration
		return nil
	})
	return response, err
}

var speechFormats = map[string]bool{"mp3": true, "opus": true, "aac": true, "flac": true, "wav": true, "pcm": true}

// passThrough takes an upstream response out of the call so the router can
// copy its body after the call ends. Closing the body ends its context.
func (inv *invocation) passThrough(value lua.LValue) (io.ReadCloser, string, error) {
	userdata, ok := value.(*lua.LUserData)
	var response *httpResponse
	if ok {
		response, ok = userdata.Value.(*httpResponse)
	}
	if !ok {
		return nil, "", errors.New("response must be an upstream response")
	}
	if !response.options.stream || response.consumed || response.buffered {
		return nil, "", errors.New("a pass-through response must be sent with stream = true and stay unread")
	}
	if response.response.StatusCode < 200 || response.response.StatusCode > 299 {
		return nil, "", errors.New("a pass-through response must be accepted (2xx)")
	}
	response.passThrough = true
	inv.keepContext = true
	body := &passThroughBody{Reader: response.reader, closer: response.response.Body, cancel: inv.cancel}
	inv.passThroughs = append(inv.passThroughs, body)
	return body, response.response.Header.Get("Content-Type"), nil
}

type passThroughBody struct {
	io.Reader
	closer io.Closer
	cancel context.CancelFunc
}

func (body *passThroughBody) Close() error {
	err := body.closer.Close()
	body.cancel()
	return err
}

// Speech serves /v1/audio/speech.
func (s *Service) Speech(ctx context.Context, meta HandlerMeta, request *models.SpeechRequest) (*models.SpeechResponse, error) {
	body := map[string]any{"model": request.Model.Name(), "input": request.Input, "voice": request.Voice}
	if request.ResponseFormat != "" {
		body["format"] = request.ResponseFormat
	}
	if request.Speed != nil {
		body["speed"] = *request.Speed
	}
	if request.Instructions != "" {
		body["instructions"] = request.Instructions
	}
	var response *models.SpeechResponse
	err := s.mediaCall(ctx, meta, HandlerSpeech, "speech", body, func(inv *invocation, result lua.LValue) error {
		options := luavalue.CheckOptions(inv.sb.L, result, "speech result", "audio", "format", "response")
		format := options.String("format", "")
		if !speechFormats[format] {
			return fmt.Errorf("format %q is not mp3, opus, aac, flac, wav or pcm", format)
		}
		if options.Has("response") {
			stream, _, err := inv.passThrough(options.Get("response"))
			if err != nil {
				return err
			}
			response = &models.SpeechResponse{Body: stream, Format: format}
			return nil
		}
		audio := options.String("audio", "")
		if audio == "" {
			return errors.New("audio is empty")
		}
		response = &models.SpeechResponse{Audio: []byte(audio), Format: format}
		return nil
	})
	return response, err
}

// GenerateImage serves /v1/images.
func (s *Service) GenerateImage(ctx context.Context, meta HandlerMeta, request *models.ImageGenerationRequest) (*models.ImageGenerationResponse, error) {
	operation := "generate"
	body := map[string]any{"model": request.Model.Name(), "prompt": request.Prompt}
	var imageBytes, maskBytes []byte
	if request.ImageB64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(request.ImageB64)
		if err != nil {
			return nil, fmt.Errorf("decode image: %w", err)
		}
		imageBytes = decoded
		body["image_name"] = request.ImageName
		operation = "variation"
		if request.Prompt != "" {
			operation = "edit"
		}
	}
	if request.MaskB64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(request.MaskB64)
		if err != nil {
			return nil, fmt.Errorf("decode mask: %w", err)
		}
		maskBytes = decoded
	}
	body["operation"] = operation
	for key, value := range map[string]string{"size": request.Size, "quality": request.Quality, "style": request.Style} {
		if value != "" {
			body[key] = value
		}
	}
	if request.N > 0 {
		body["n"] = request.N
	}
	var response *models.ImageGenerationResponse
	spec, err := s.requestSpec(ctx, meta, HandlerImages, "images")
	if err != nil {
		return nil, err
	}
	err = s.recordedCall(meta, spec, func(inv *invocation) error {
		var requestValue lua.LValue
		if inv.provider != nil && inv.provider.Media == "handles" {
			scope, scopeErr := inv.ensureBlobScope()
			if scopeErr != nil {
				return scopeErr
			}
			limit := inv.effectiveMaxUploadBytes()
			if len(imageBytes) > 0 {
				blob, putErr := scope.PutBytes(imageBytes, blobstore.PutOptions{MIME: http.DetectContentType(imageBytes), Filename: request.ImageName, MaxBytes: limit})
				if putErr != nil {
					return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, putErr.Error())}
				}
				body["image_blob"] = &blobHandle{blob: blob}
			}
			if len(maskBytes) > 0 {
				blob, putErr := scope.PutBytes(maskBytes, blobstore.PutOptions{MIME: http.DetectContentType(maskBytes), Filename: "mask.png", MaxBytes: limit})
				if putErr != nil {
					return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, putErr.Error())}
				}
				body["mask_blob"] = &blobHandle{blob: blob}
			}
			requestValue = inv.pushWithBlobs(body)
		} else {
			if len(imageBytes) > 0 {
				body["image"] = string(imageBytes)
			}
			if len(maskBytes) > 0 {
				body["mask"] = string(maskBytes)
			}
			requestValue = inv.push(body)
		}
		results, callErr := inv.callFunction(inv.functions.handlers[HandlerImages], 1, inv.ctxValue(), requestValue)
		if callErr != nil {
			return callErr
		}
		result := results[0]
		table, ok := result.(*lua.LTable)
		if !ok {
			return &crashError{cause: "images returns an invalid result: the result must be a table", closeState: false}
		}
		images, ok := table.RawGetString("images").(*lua.LTable)
		if !ok || images.Len() == 0 {
			return &crashError{cause: "images returns an invalid result: images must hold at least one image", closeState: false}
		}
		response = &models.ImageGenerationResponse{Created: time.Now().Unix()}
		for i := 1; i <= images.Len(); i++ {
			image := luavalue.CheckOptions(inv.sb.L, images.RawGetInt(i), "images result", "data", "url", "revised_prompt", "content_type")
			entry := models.ImageData{RevisedPrompt: image.String("revised_prompt", "")}
			switch {
			case image.Has("data"):
				encoded := base64.StdEncoding.EncodeToString([]byte(image.String("data", "")))
				if request.ResponseFormat == "url" {
					entry.URL = "data:" + image.String("content_type", "image/png") + ";base64," + encoded
				} else {
					entry.B64JSON = encoded
				}
			case image.Has("url"):
				entry.URL = image.String("url", "")
			default:
				return &crashError{cause: fmt.Sprintf("images returns an invalid result: image %d has neither data nor url", i), closeState: false}
			}
			response.Data = append(response.Data, entry)
		}
		inv.media.Images = len(response.Data)
		if rawUsage := table.RawGetString("usage"); rawUsage != lua.LNil {
			var decoded struct {
				InputTokens  int      `json:"input_tokens"`
				OutputTokens int      `json:"output_tokens"`
				Cost         *float64 `json:"cost"`
			}
			if decodeErr := decodeLuaJSON(rawUsage, &decoded); decodeErr != nil {
				return &crashError{cause: "images returns an invalid result: " + decodeErr.Error(), closeState: false}
			}
			if decoded.InputTokens > 0 || decoded.OutputTokens > 0 {
				inv.media.Usage = &models.ChatCompletionUsage{
					PromptTokens:     decoded.InputTokens,
					CompletionTokens: decoded.OutputTokens,
					TotalTokens:      decoded.InputTokens + decoded.OutputTokens,
				}
			}
			if decoded.Cost != nil {
				inv.media.Cost = &ReportedCost{Amount: *decoded.Cost, Currency: "USD"}
			}
		}
		return nil
	})
	return response, err
}

// Moderate serves /v1/moderations.
func (s *Service) Moderate(ctx context.Context, meta HandlerMeta, request *models.ModerationRequest) (*models.ModerationResponse, error) {
	body := map[string]any{"model": request.Model.Name(), "input": request.Input}
	var response *models.ModerationResponse
	err := s.mediaCall(ctx, meta, HandlerModerations, "moderations", body, func(inv *invocation, result lua.LValue) error {
		var decoded struct {
			Results []models.ModerationResult `json:"results"`
		}
		if err := decodeLuaJSON(result, &decoded); err != nil {
			return err
		}
		if len(decoded.Results) != len(request.Input) {
			return fmt.Errorf("%d results for %d inputs", len(decoded.Results), len(request.Input))
		}
		for index := range decoded.Results {
			if decoded.Results[index].Categories == nil {
				decoded.Results[index].Categories = map[string]bool{}
			}
			if decoded.Results[index].CategoryScores == nil {
				decoded.Results[index].CategoryScores = map[string]float64{}
			}
		}
		response = &models.ModerationResponse{ID: models.NewModerationID(), Model: meta.Model.String(), Results: decoded.Results}
		return nil
	})
	return response, err
}

var videoStatuses = map[string]bool{"pending": true, "in_progress": true, "completed": true, "failed": true, "cancelled": true, "expired": true}

func (s *Service) videoCall(ctx context.Context, meta HandlerMeta, function string, body map[string]any, read func(inv *invocation, result lua.LValue) error) error {
	spec, err := s.requestSpec(ctx, meta, HandlerVideos, "videos")
	if err != nil {
		return err
	}
	return s.recordedCall(meta, spec, func(inv *invocation) error {
		results, err := inv.callFunction(inv.functions.videos[function], 1, inv.ctxValue(), inv.push(body))
		if err != nil {
			return err
		}
		if err := read(inv, results[0]); err != nil {
			return &crashError{cause: "videos." + function + " returns an invalid result: " + err.Error()}
		}
		return nil
	})
}

func videoJob(result lua.LValue) (*models.VideoGenerationResponse, error) {
	var decoded struct {
		ID           string   `json:"id"`
		Status       string   `json:"status"`
		GenerationID string   `json:"generation_id"`
		URLs         []string `json:"urls"`
		Usage        *struct {
			Cost *float64 `json:"cost"`
		} `json:"usage"`
		Error any `json:"error"`
	}
	if err := decodeLuaJSON(result, &decoded); err != nil {
		return nil, err
	}
	if decoded.ID == "" || !videoStatuses[decoded.Status] {
		return nil, errors.New("a job needs id and a known status")
	}
	job := &models.VideoGenerationResponse{ID: decoded.ID, Status: decoded.Status, GenerationID: decoded.GenerationID, UnsignedURLs: decoded.URLs}
	if decoded.Usage != nil {
		job.Usage = &models.VideoGenerationUsage{Cost: decoded.Usage.Cost}
	}
	switch typed := decoded.Error.(type) {
	case string:
		job.Error = typed
	case map[string]any:
		if message, ok := typed["message"].(string); ok {
			job.Error = message
		}
	}
	return job, nil
}

// SubmitVideo serves POST /v1/videos.
func (s *Service) SubmitVideo(ctx context.Context, meta HandlerMeta, request *models.VideoGenerationRequest) (*models.VideoGenerationResponse, error) {
	raw, err := toMap(request)
	if err != nil {
		return nil, err
	}
	delete(raw, "callback_url")
	delete(raw, "session_id")
	if options, ok := raw["provider"]; ok {
		raw["options"] = options
		delete(raw, "provider")
	}
	raw["model"] = request.Model.Name()
	var job *models.VideoGenerationResponse
	spec, err := s.requestSpec(ctx, meta, HandlerVideos, "videos")
	if err != nil {
		return nil, err
	}
	err = s.recordedCall(meta, spec, func(inv *invocation) error {
		var requestValue lua.LValue
		if inv.provider != nil && inv.provider.Media == "handles" {
			if convertErr := inv.convertVideoMediaToBlobs(raw); convertErr != nil {
				return &PluginError{PluginID: inv.record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeInvalidRequest, convertErr.Error())}
			}
			requestValue = inv.pushWithBlobs(raw)
		} else {
			requestValue = inv.push(raw)
		}
		results, callErr := inv.callFunction(inv.functions.videos["create"], 1, inv.ctxValue(), requestValue)
		if callErr != nil {
			return callErr
		}
		parsed, parseErr := videoJob(results[0])
		if parseErr != nil {
			return &crashError{cause: "videos.create returns an invalid result: " + parseErr.Error()}
		}
		job = parsed
		return nil
	})
	return job, err
}

// PollVideo serves GET /v1/videos/{id}.
func (s *Service) PollVideo(ctx context.Context, meta HandlerMeta, model models.ModelId, jobID string) (*models.VideoGenerationResponse, error) {
	var job *models.VideoGenerationResponse
	err := s.videoCall(ctx, meta, "poll", map[string]any{"model": model.Name(), "job_id": jobID}, func(inv *invocation, result lua.LValue) error {
		parsed, err := videoJob(result)
		job = parsed
		return err
	})
	return job, err
}

// VideoContent serves GET /v1/videos/{id}/content.
func (s *Service) VideoContent(ctx context.Context, meta HandlerMeta, model models.ModelId, jobID string, index int) (*models.VideoContentResponse, error) {
	var content *models.VideoContentResponse
	err := s.videoCall(ctx, meta, "content", map[string]any{"model": model.Name(), "job_id": jobID, "index": index}, func(inv *invocation, result lua.LValue) error {
		options := luavalue.CheckOptions(inv.sb.L, result, "videos.content result", "data", "content_type", "response")
		contentType := options.String("content_type", "")
		if options.Has("response") {
			stream, upstreamType, err := inv.passThrough(options.Get("response"))
			if err != nil {
				return err
			}
			if contentType == "" {
				contentType = upstreamType
			}
			content = &models.VideoContentResponse{Body: stream, ContentType: models.VideoContentType(contentType)}
			return nil
		}
		data := options.String("data", "")
		if data == "" {
			return errors.New("data is empty")
		}
		if contentType == "" {
			contentType = http.DetectContentType([]byte(data))
		}
		content = &models.VideoContentResponse{Video: []byte(data), ContentType: models.VideoContentType(contentType)}
		return nil
	})
	return content, err
}
