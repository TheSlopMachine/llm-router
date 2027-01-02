// Package models defines all shared data structures for llm-router.
package models

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/config"
)

// RouterVersion is obsolete: router identity ships via main.RouterVersion,
// plugin compatibility via luaplugin.PluginAPIVersion.

// ─────────────────────────────────────────────
// ModelId
// ─────────────────────────────────────────────

// ModelId uniquely identifies a model in the format: provider/model-name[:version]
type ModelId string

func (m ModelId) String() string { return string(m) }

// Parse splits a ModelId into providerID and model name. Both parts must be
// non-empty: "/model" and "provider/" are rejected instead of routing with
// an empty half.
func (m ModelId) Parse() (providerID, model string, err error) {
	idString := string(m)
	idx := strings.Index(idString, "/")
	if idx == -1 {
		return "", "", fmt.Errorf("invalid ModelId %q: missing '/' separator (expected provider/model-name)", idString)
	}
	providerID, model = idString[:idx], idString[idx+1:]
	if providerID == "" || model == "" {
		return "", "", fmt.Errorf("invalid ModelId %q: provider and model must be non-empty", idString)
	}
	return providerID, model, nil
}

// ParseFull splits a ModelId into adapter type, qualifier, and model name.
func (m ModelId) ParseFull() (adapterType, qualifier, model string, err error) {
	providerID, model, err := m.Parse()
	if err != nil {
		return "", "", "", err
	}
	if idx := strings.Index(providerID, ":"); idx != -1 {
		return providerID[:idx], providerID[idx+1:], model, nil
	}
	return providerID, "", model, nil
}

// ParsedModelId groups ModelId parse outputs. New code prefers this over
// the multi-return Parse/ParseFull pair; existing callers stay untouched.
type ParsedModelId struct {
	ProviderID  string
	AdapterType string
	Qualifier   string
	Model       string
}

// ParseStructured parses a ModelId into its structured form.
func (m ModelId) ParseStructured() (ParsedModelId, error) {
	adapterType, qualifier, model, err := m.ParseFull()
	if err != nil {
		return ParsedModelId{}, err
	}
	providerID, _, _ := m.Parse()
	return ParsedModelId{
		ProviderID:  providerID,
		AdapterType: adapterType,
		Qualifier:   qualifier,
		Model:       model,
	}, nil
}

// Name returns the model name without the provider prefix: everything after
// the first '/'. Plugins sending the bare name upstream use this instead of
// hand-rolled stripping. Invalid ids yield the full id unchanged.
func (m ModelId) Name() string {
	if _, model, err := m.Parse(); err == nil {
		return model
	}
	return string(m)
}

// ─────────────────────────────────────────────
// OpenAI-compatible wire types
// ─────────────────────────────────────────────

type ChatMessageContentPart struct {
	Type        string                   `json:"type,omitempty"`
	Text        string                   `json:"text,omitempty"`
	ToolUseID   string                   `json:"tool_use_id,omitempty"`
	ID          string                   `json:"id,omitempty"`
	Name        string                   `json:"name,omitempty"`
	Input       json.RawMessage          `json:"input,omitempty"`
	ImageURL    *ChatMessageImageURL     `json:"image_url,omitempty"`
	VideoURL    *ChatMessageVideoURL     `json:"video_url,omitempty"`
	InputAudio  *ChatMessageInputAudio   `json:"input_audio,omitempty"`
	File        *ChatMessageFile         `json:"file,omitempty"`
	Content     []ChatMessageContentPart `json:"-"`
	ContentText string                   `json:"-"`
}

// ChatMessageFile is an OpenAI file content part: FileData is the document
// as a base64 data: URL, Filename its original name. Files travel inline
// only: the router keeps no file store, so file_id references are rejected.
type ChatMessageFile struct {
	FileData string `json:"file_data,omitempty"`
	Filename string `json:"filename,omitempty"`
}

// ErrInvalidAttachment marks an image or file part the router cannot carry.
var ErrInvalidAttachment = errors.New("invalid attachment")

// parseChatMessageFile decodes and validates a chat file part body.
func parseChatMessageFile(raw json.RawMessage) (*ChatMessageFile, error) {
	var body struct {
		FileData string `json:"file_data"`
		FileID   string `json:"file_id"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	return newChatMessageFile(body.FileData, body.FileID, body.Filename)
}

// newChatMessageFile validates an inline file: file_data must be a base64
// data: URL; a bare file_id is rejected because no file store exists.
func newChatMessageFile(fileData, fileID, filename string) (*ChatMessageFile, error) {
	if fileID != "" && fileData == "" {
		return nil, fmt.Errorf("%w: file_id is not supported, the router keeps no file store; send file_data", ErrInvalidAttachment)
	}
	if !IsBase64DataURL(fileData) {
		return nil, fmt.Errorf("%w: file_data must be a base64 data: URL", ErrInvalidAttachment)
	}
	return &ChatMessageFile{FileData: fileData, Filename: filename}, nil
}

// IsBase64DataURL reports a "data:<mime>;base64,<payload>" URL with a payload.
func IsBase64DataURL(s string) bool {
	if !strings.HasPrefix(s, "data:") {
		return false
	}
	head, payload, ok := strings.Cut(s, ",")
	return ok && payload != "" && strings.HasSuffix(head, ";base64")
}

// ChatMessageImageURL is an OpenAI image_url content part. URL is either a
// remote http(s) URL or a data: URL carrying base64 bytes inline.
type ChatMessageImageURL struct {
	URL    string `json:"url,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ChatMessageVideoURL is an OpenRouter/OpenAI-style video_url content part.
// URL is either a remote http(s) URL or a base64 data: URL.
type ChatMessageVideoURL struct {
	URL        string `json:"url,omitempty"`
	Processing string `json:"processing,omitempty"`
}

// ChatMessageInputAudio is an OpenAI/OpenRouter input_audio content part.
// Data is base64 audio (or a data:/http URL), Format is wav, mp3, aiff, aac,
// ogg, flac, m4a, pcm16, pcm24, etc.
type ChatMessageInputAudio struct {
	Data   string `json:"data,omitempty"`
	Format string `json:"format,omitempty"`
}

func (p *ChatMessageContentPart) UnmarshalJSON(data []byte) error {
	type rawPart struct {
		Type       string          `json:"type,omitempty"`
		Text       string          `json:"text,omitempty"`
		ToolUseID  string          `json:"tool_use_id,omitempty"`
		ID         string          `json:"id,omitempty"`
		Name       string          `json:"name,omitempty"`
		Input      json.RawMessage `json:"input,omitempty"`
		ImageURL   json.RawMessage `json:"image_url,omitempty"`
		VideoURL   json.RawMessage `json:"video_url,omitempty"`
		InputAudio json.RawMessage `json:"input_audio,omitempty"`
		File       json.RawMessage `json:"file,omitempty"`
		Content    json.RawMessage `json:"content,omitempty"`
	}
	var raw rawPart
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Type = raw.Type
	p.Text = raw.Text
	p.ToolUseID = raw.ToolUseID
	p.ID = raw.ID
	p.Name = raw.Name
	p.Input = raw.Input
	if trimmed := strings.TrimSpace(string(raw.ImageURL)); trimmed != "" && trimmed != "null" {
		var imageURL ChatMessageImageURL
		if err := json.Unmarshal(raw.ImageURL, &imageURL); err != nil {
			return err
		}
		p.ImageURL = &imageURL
	}
	if trimmed := strings.TrimSpace(string(raw.VideoURL)); trimmed != "" && trimmed != "null" {
		var videoURL ChatMessageVideoURL
		if err := json.Unmarshal(raw.VideoURL, &videoURL); err != nil {
			return err
		}
		p.VideoURL = &videoURL
	}
	if trimmed := strings.TrimSpace(string(raw.InputAudio)); trimmed != "" && trimmed != "null" {
		var inputAudio ChatMessageInputAudio
		if err := json.Unmarshal(raw.InputAudio, &inputAudio); err != nil {
			return err
		}
		p.InputAudio = &inputAudio
	}
	if trimmed := strings.TrimSpace(string(raw.File)); trimmed != "" && trimmed != "null" {
		file, err := parseChatMessageFile(raw.File)
		if err != nil {
			return err
		}
		p.File = file
	} else if p.Type == "file" {
		return fmt.Errorf("%w: file part without file body", ErrInvalidAttachment)
	}
	rawContent := strings.TrimSpace(string(raw.Content))
	switch {
	case rawContent == "", rawContent == "null":
	case strings.HasPrefix(rawContent, "\""):
		if err := json.Unmarshal(raw.Content, &p.ContentText); err != nil {
			return err
		}
	case strings.HasPrefix(rawContent, "["):
		if err := json.Unmarshal(raw.Content, &p.Content); err != nil {
			return err
		}
	}
	return nil
}

func (p ChatMessageContentPart) MarshalJSON() ([]byte, error) {
	type rawPart struct {
		Type       string                 `json:"type,omitempty"`
		Text       string                 `json:"text,omitempty"`
		ToolUseID  string                 `json:"tool_use_id,omitempty"`
		ID         string                 `json:"id,omitempty"`
		Name       string                 `json:"name,omitempty"`
		Input      json.RawMessage        `json:"input,omitempty"`
		ImageURL   *ChatMessageImageURL   `json:"image_url,omitempty"`
		VideoURL   *ChatMessageVideoURL   `json:"video_url,omitempty"`
		InputAudio *ChatMessageInputAudio `json:"input_audio,omitempty"`
		File       *ChatMessageFile       `json:"file,omitempty"`
		Content    any                    `json:"content,omitempty"`
	}
	out := rawPart{
		Type: p.Type, Text: p.Text, ToolUseID: p.ToolUseID,
		ID: p.ID, Name: p.Name, Input: p.Input,
		ImageURL: p.ImageURL, VideoURL: p.VideoURL, InputAudio: p.InputAudio, File: p.File,
	}
	if len(p.Content) > 0 {
		out.Content = p.Content
	} else if p.ContentText != "" {
		out.Content = p.ContentText
	}
	return json.Marshal(out)
}

func (p ChatMessageContentPart) TextContent() string {
	if text := strings.TrimSpace(p.Text); text != "" {
		return text
	}
	if text := strings.TrimSpace(p.ContentText); text != "" {
		return text
	}
	parts := make([]string, 0, len(p.Content))
	for _, child := range p.Content {
		if text := strings.TrimSpace(child.TextContent()); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

type ChatToolFunction struct {
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Arguments   string         `json:"arguments,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
}

type ChatToolCall struct {
	Index        *int                   `json:"index,omitempty"`
	ID           string                 `json:"id,omitempty"`
	Type         string                 `json:"type,omitempty"`
	Function     ChatToolFunction       `json:"function"`
	ExtraContent map[string]interface{} `json:"extra_content,omitempty"`
}

type ChatTool struct {
	Type        string            `json:"type,omitempty"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Parameters  map[string]any    `json:"parameters,omitempty"`
	InputSchema map[string]any    `json:"input_schema,omitempty"`
	Function    *ChatToolFunction `json:"function,omitempty"`
	Strict      *bool             `json:"strict,omitempty"`
}

// ChatMessage is a single turn in a conversation.
//
// Content carries plain-text turns. ContentParts carries vision/audio turns:
// on the wire both serialize as the OpenAI `content` field (string or part
// array); the split property exists so the generated API schema documents
// both shapes. Custom MarshalJSON/UnmarshalJSON own the wire mapping, so
// these tags serve the spec generator only.
type ChatMessage struct {
	Role         string                   `json:"role" example:"user" enums:"system,user,assistant,tool,developer"`
	Content      string                   `json:"content,omitempty" example:"Hello, how are you?"`
	ContentParts []ChatMessageContentPart `json:"content_parts,omitempty"`
	ToolCalls    []ChatToolCall           `json:"tool_calls,omitempty"`
	ToolCallID   string                   `json:"tool_call_id,omitempty"`
	Name         string                   `json:"name,omitempty"`
	Refusal      *string                  `json:"refusal,omitempty"`
	// ReasoningContent carries chain-of-thought text exposed by reasoning
	// models (DeepSeek `reasoning_content`, Groq `reasoning`).
	ReasoningContent string `json:"reasoning_content,omitempty"`
	// ReasoningSignature is an opaque upstream signature of the reasoning,
	// kept for replay.
	ReasoningSignature string `json:"reasoning_signature,omitempty"`
	// Annotations are citations of the content.
	Annotations []ChatAnnotation `json:"annotations,omitempty"`
	// Images are generated images of an assistant turn.
	Images []ChatImage `json:"images,omitempty"`
	// Audio is generated audio of an assistant turn.
	Audio *ChatAudio `json:"audio,omitempty"`
}

// ChatAnnotation is one citation of assistant content.
type ChatAnnotation struct {
	Type        string           `json:"type"`
	URLCitation *ChatURLCitation `json:"url_citation,omitempty"`
}

// ChatURLCitation is a web citation with its character range.
type ChatURLCitation struct {
	URL        string `json:"url"`
	Title      string `json:"title,omitempty"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
}

// ChatImage is one generated image, as a data URL or a remote URL.
type ChatImage struct {
	Type          string       `json:"type"`
	ImageURL      ChatImageURL `json:"image_url"`
	RevisedPrompt string       `json:"revised_prompt,omitempty"`
}

// ChatImageURL holds the address of a generated image.
type ChatImageURL struct {
	URL string `json:"url"`
}

// ChatAudio is generated audio with its transcript.
type ChatAudio struct {
	ID         string `json:"id,omitempty"`
	Data       string `json:"data,omitempty"`
	Format     string `json:"format,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
}

func (m *ChatMessage) UnmarshalJSON(data []byte) error {
	type rawMessage struct {
		Role               string           `json:"role"`
		Content            json.RawMessage  `json:"content"`
		ToolCalls          []ChatToolCall   `json:"tool_calls,omitempty"`
		ToolCallID         string           `json:"tool_call_id,omitempty"`
		Name               string           `json:"name,omitempty"`
		Refusal            *string          `json:"refusal,omitempty"`
		ReasoningContent   string           `json:"reasoning_content,omitempty"`
		ReasoningSignature string           `json:"reasoning_signature,omitempty"`
		Annotations        []ChatAnnotation `json:"annotations,omitempty"`
		Images             []ChatImage      `json:"images,omitempty"`
		Audio              *ChatAudio       `json:"audio,omitempty"`
		// Groq-style alias.
		Reasoning string `json:"reasoning,omitempty"`
	}
	var raw rawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Role = raw.Role
	m.ToolCalls = raw.ToolCalls
	m.ToolCallID = raw.ToolCallID
	m.Name = raw.Name
	m.Refusal = raw.Refusal
	m.ReasoningContent = raw.ReasoningContent
	if m.ReasoningContent == "" {
		m.ReasoningContent = raw.Reasoning
	}
	m.ReasoningSignature = raw.ReasoningSignature
	m.Annotations = raw.Annotations
	m.Images = raw.Images
	m.Audio = raw.Audio
	m.Content = ""
	m.ContentParts = nil
	rawContent := strings.TrimSpace(string(raw.Content))
	switch {
	case rawContent == "", rawContent == "null":
	case strings.HasPrefix(rawContent, "\""):
		if err := json.Unmarshal(raw.Content, &m.Content); err != nil {
			return err
		}
	case strings.HasPrefix(rawContent, "["):
		if err := json.Unmarshal(raw.Content, &m.ContentParts); err != nil {
			return err
		}
		m.Content = flattenContentParts(m.ContentParts)
	default:
		return fmt.Errorf("unsupported message content shape")
	}
	return nil
}

func (m ChatMessage) MarshalJSON() ([]byte, error) {
	type rawMessage struct {
		// omitempty: stream deltas without a role must not emit "role":"" —
		// strict clients (older Zed) reject an empty string as an invalid role.
		Role               string           `json:"role,omitempty"`
		Content            any              `json:"content"`
		ToolCalls          []ChatToolCall   `json:"tool_calls,omitempty"`
		ToolCallID         string           `json:"tool_call_id,omitempty"`
		Name               string           `json:"name,omitempty"`
		Refusal            *string          `json:"refusal,omitempty"`
		ReasoningContent   string           `json:"reasoning_content,omitempty"`
		ReasoningSignature string           `json:"reasoning_signature,omitempty"`
		Annotations        []ChatAnnotation `json:"annotations,omitempty"`
		Images             []ChatImage      `json:"images,omitempty"`
		Audio              *ChatAudio       `json:"audio,omitempty"`
	}
	content := any(m.Content)
	if len(m.ContentParts) > 0 {
		content = m.ContentParts
	}
	return json.Marshal(rawMessage{
		Role: m.Role, Content: content, ToolCalls: m.ToolCalls,
		ToolCallID: m.ToolCallID, Name: m.Name, Refusal: m.Refusal,
		ReasoningContent: m.ReasoningContent, ReasoningSignature: m.ReasoningSignature,
		Annotations: m.Annotations, Images: m.Images, Audio: m.Audio,
	})
}

func (m ChatMessage) TextContent() string {
	parts := make([]string, 0, len(m.ToolCalls)+1)
	if text := strings.TrimSpace(m.Content); text != "" {
		parts = append(parts, text)
	} else if len(m.ContentParts) > 0 {
		if text := strings.TrimSpace(flattenContentParts(m.ContentParts)); text != "" {
			parts = append(parts, text)
		}
	}
	for _, toolCall := range m.ToolCalls {
		if name := strings.TrimSpace(toolCall.Function.Name); name != "" {
			parts = append(parts, name)
		}
		if args := strings.TrimSpace(toolCall.Function.Arguments); args != "" {
			parts = append(parts, args)
		}
	}
	return strings.Join(parts, "\n")
}

// InputModalities lists the non-text input modalities the request's content
// parts use, in the fixed order image, audio, video, file. Inline file data
// URLs classify by MIME prefix.
func (r *ChatCompletionRequest) InputModalities() []string {
	var image, audio, video, file bool
	for _, message := range r.Messages {
		for _, part := range message.ContentParts {
			if part.ImageURL != nil {
				image = true
			}
			if part.VideoURL != nil {
				video = true
			}
			if part.InputAudio != nil {
				audio = true
			}
			if part.File != nil {
				switch fileDataMIMEPrefix(part.File.FileData) {
				case "video/":
					video = true
				case "audio/":
					audio = true
				case "image/":
					image = true
				default:
					file = true
				}
			}
		}
	}
	var used []string
	if image {
		used = append(used, "image")
	}
	if audio {
		used = append(used, "audio")
	}
	if video {
		used = append(used, "video")
	}
	if file {
		used = append(used, "file")
	}
	return used
}

func fileDataMIMEPrefix(dataURL string) string {
	if !strings.HasPrefix(dataURL, "data:") {
		return ""
	}
	head, _, ok := strings.Cut(dataURL[len("data:"):], ",")
	if !ok {
		return ""
	}
	mime := strings.ToLower(strings.TrimSpace(head))
	for _, prefix := range []string{"video/", "audio/", "image/"} {
		if strings.HasPrefix(mime, prefix) {
			return prefix
		}
	}
	return ""
}

// EstimateAttachmentTokens provides a rough fallback token count for non-text
// attachments in local token estimation endpoints.
func (r *ChatCompletionRequest) EstimateAttachmentTokens() int {
	tokens := 0
	for _, message := range r.Messages {
		for _, part := range message.ContentParts {
			switch {
			case part.ImageURL != nil:
				tokens += 258
			case part.VideoURL != nil:
				tokens += 512
			case part.InputAudio != nil:
				tokens += 128
			case part.File != nil:
				tokens += 256
			}
		}
	}
	return tokens
}

func flattenContentParts(parts []ChatMessageContentPart) string {
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if text := strings.TrimSpace(part.TextContent()); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n")
}

// StreamOptions for streaming
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// ChatCompletionRequest is the incoming /v1/chat/completions body.
//
// Alias fields translate derivative clients without new paths: RandomSeed
// (Mistral `random_seed`), Options/Format/Think/KeepAlive (Ollama `options`,
// `format`, `think`, `keep_alive`), Reasoning (OpenRouter
// `reasoning{effort,max_tokens}`), PromptCacheKey/Guardrails (accepted and
// ignored). NormalizeAliases folds every mapped alias into its canonical
// field; unknown fields are ignored by the JSON decoder.
type ChatCompletionRequest struct {
	Model               ModelId        `json:"model" example:"openai/gpt-4o"`
	Messages            []ChatMessage  `json:"messages"`
	Tools               []ChatTool     `json:"tools,omitempty"`
	ToolChoice          any            `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool          `json:"parallel_tool_calls,omitempty"`
	Stream              bool           `json:"stream,omitempty" example:"false"`
	StreamOptions       *StreamOptions `json:"stream_options,omitempty"`
	MaxTokens           *int           `json:"max_tokens,omitempty" example:"1000"`
	MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
	Temperature         *float64       `json:"temperature,omitempty" example:"0.7"`
	TopP                *float64       `json:"top_p,omitempty" example:"1.0"`
	N                   *int           `json:"n,omitempty"`
	// Stop is a string, a list of strings, or nil (polymorphic by design).
	Stop             any      `json:"stop,omitempty"`
	Seed             *int64   `json:"seed,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
	Logprobs         *bool    `json:"logprobs,omitempty"`
	TopLogprobs      *int     `json:"top_logprobs,omitempty"`
	// ResponseFormat is a free-form object (json_object, json_schema, ...).
	ResponseFormat  any     `json:"response_format,omitempty"`
	User            *string `json:"user,omitempty"`
	ServiceTier     *string `json:"service_tier,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
	Verbosity       *string `json:"verbosity,omitempty"`
	// RandomSeed is the Mistral `random_seed` alias for Seed.
	RandomSeed *int64 `json:"random_seed,omitempty"`
	// Options carries Ollama `options{temperature,top_p,seed,stop,num_predict,num_ctx,top_k}`.
	Options map[string]any `json:"options,omitempty"`
	// Format carries the Ollama `format` alias for ResponseFormat.
	Format any `json:"format,omitempty"`
	// Think carries the Ollama `think` flag (accepted, reasoning stays model-driven).
	Think any `json:"think,omitempty"`
	// KeepAlive carries the Ollama `keep_alive` hint (accepted, ignored).
	KeepAlive any `json:"keep_alive,omitempty"`
	// Reasoning carries the OpenRouter `reasoning{effort,max_tokens}` envelope.
	Reasoning *ReasoningConfig `json:"reasoning,omitempty"`
	// PromptCacheKey is accepted as a provider-side caching hint and also
	// serves as a fallback session identifier when no explicit session_id is set.
	PromptCacheKey any `json:"prompt_cache_key,omitempty"`
	// SessionID accepts an explicit client session identifier and is cleared
	// by NormalizeAliases into ClientSessionID so strict upstreams never see
	// an unexpected JSON property.
	SessionID string `json:"session_id,omitempty"`
	// ClientSessionID carries the normalized explicit session hint internally.
	ClientSessionID string `json:"-"`
	// Guardrails is accepted and ignored (Mistral-side safety config).
	Guardrails any `json:"guardrails,omitempty"`
}

// ReasoningConfig is the OpenRouter `reasoning` envelope: effort maps to
// ReasoningEffort, MaxTokens caps reasoning output.
type ReasoningConfig struct {
	Effort    string `json:"effort,omitempty"`
	MaxTokens *int   `json:"max_tokens,omitempty"`
	Exclude   *bool  `json:"exclude,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
}

// InputTexts lists the texts EstimateInputTokens counts for the request:
// message content, text parts, tool call names and arguments, tool names.
func (r *ChatCompletionRequest) InputTexts() []string {
	var output []string
	for _, message := range r.Messages {
		if strings.TrimSpace(message.Content) != "" {
			output = append(output, message.Content)
		}
		for _, part := range message.ContentParts {
			if text := strings.TrimSpace(part.TextContent()); text != "" {
				output = append(output, text)
			}
		}
		for _, toolCall := range message.ToolCalls {
			if toolCall.Function.Name != "" {
				output = append(output, toolCall.Function.Name)
			}
			if strings.TrimSpace(toolCall.Function.Arguments) != "" {
				output = append(output, toolCall.Function.Arguments)
			}
		}
	}
	for _, tool := range r.Tools {
		if tool.Function != nil && tool.Function.Name != "" {
			output = append(output, tool.Function.Name)
		}
	}
	return output
}

// NormalizeAliases folds derivative-client alias fields into their canonical
// counterparts. Canonical fields win on conflict; unmapped aliases stay
// accepted and ignored.
func (r *ChatCompletionRequest) NormalizeAliases() {
	if r.SessionID != "" {
		if r.ClientSessionID == "" {
			r.ClientSessionID = strings.TrimSpace(r.SessionID)
		}
		r.SessionID = ""
	}
	if r.ClientSessionID == "" {
		if key, ok := r.PromptCacheKey.(string); ok {
			r.ClientSessionID = strings.TrimSpace(key)
		}
	}
	if r.Seed == nil && r.RandomSeed != nil {
		r.Seed = r.RandomSeed
	}
	if r.Reasoning != nil {
		if r.ReasoningEffort == nil && r.Reasoning.Effort != "" {
			e := r.Reasoning.Effort
			r.ReasoningEffort = &e
		}
		if r.MaxCompletionTokens == nil && r.Reasoning.MaxTokens != nil {
			m := *r.Reasoning.MaxTokens
			r.MaxCompletionTokens = &m
		}
	}
	if r.ResponseFormat == nil && r.Format != nil {
		r.ResponseFormat = r.Format
	}
	if len(r.Options) == 0 {
		return
	}
	num := func(key string) (float64, bool) {
		v, ok := r.Options[key]
		if !ok {
			return 0, false
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		}
		return 0, false
	}
	if r.Temperature == nil {
		if v, ok := num("temperature"); ok {
			r.Temperature = &v
		}
	}
	if r.TopP == nil {
		if v, ok := num("top_p"); ok {
			r.TopP = &v
		}
	}
	if r.Seed == nil {
		if v, ok := num("seed"); ok {
			s := int64(v)
			r.Seed = &s
		}
	}
	if r.Stop == nil {
		if v, ok := r.Options["stop"]; ok {
			r.Stop = v
		}
	}
	if r.MaxTokens == nil {
		if v, ok := num("num_predict"); ok && v > 0 {
			maxTokens := int(v)
			r.MaxTokens = &maxTokens
		}
	}
}

// ChatCompletionResponse mirrors the OpenAI response schema.
type ChatCompletionResponse struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	Created           int64                  `json:"created"`
	Model             string                 `json:"model"`
	Choices           []ChatCompletionChoice `json:"choices"`
	Usage             ChatCompletionUsage    `json:"usage"`
	SystemFingerprint *string                `json:"system_fingerprint,omitempty"`
	ServiceTier       *string                `json:"service_tier,omitempty"`
}

type ChatCompletionChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
	Logprobs     any         `json:"logprobs,omitempty"`
}

type ChatCompletionUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	// Cost is the charge the upstream reported for the request, in USD.
	Cost *float64 `json:"cost,omitempty"`
}

// PromptTokensDetails is the OpenAI/OpenRouter breakdown of prompt-side tokens.
type PromptTokensDetails struct {
	CachedTokens     int `json:"cached_tokens,omitempty"`
	AudioTokens      int `json:"audio_tokens,omitempty"`
	ImageTokens      int `json:"image_tokens,omitempty"`
	VideoTokens      int `json:"video_tokens,omitempty"`
	FileTokens       int `json:"file_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// CompletionTokensDetails is the OpenAI/OpenRouter breakdown of completion-side tokens.
type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
	AudioTokens     int `json:"audio_tokens,omitempty"`
	ImageTokens     int `json:"image_tokens,omitempty"`
}

// StreamChunk is a single SSE data payload for streaming responses.
type StreamChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object"`
	Created int64                `json:"created"`
	Model   string               `json:"model"`
	Choices []StreamChunkChoice  `json:"choices"`
	Usage   *ChatCompletionUsage `json:"usage,omitempty"`
}

type StreamChunkChoice struct {
	Index        int         `json:"index"`
	Delta        ChatMessage `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
	Logprobs     any         `json:"logprobs,omitempty"`
}

// ModelReasoning describes reasoning support of a model (OpenRouter-style).
type ModelReasoning struct {
	// SupportedEfforts in descending effort order (highest first).
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
	DefaultEffort    string   `json:"default_effort,omitempty"`
	DefaultEnabled   bool     `json:"default_enabled,omitempty"`
	Mandatory        bool     `json:"mandatory,omitempty"`
	// SupportsMaxTokens: the model takes a thinking budget (reasoning.max_tokens).
	SupportsMaxTokens bool `json:"supports_max_tokens,omitempty"`
	// MaxBudgetTokens is the largest thinking token budget the model accepts.
	MaxBudgetTokens int64 `json:"max_budget_tokens,omitempty"`
}

// ModelInfo contains metadata about a specific model.
// Field style follows the OpenRouter model schema where applicable.
type ModelInfo struct {
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	Description   string `json:"description,omitempty"`
	RPM           int64  `json:"rpm"`
	TPM           int64  `json:"tpm"`
	RPD           int64  `json:"rpd"`
	ContextWindow int64  `json:"context_window,omitempty"`
	MaxTokens     int64  `json:"max_tokens,omitempty"`

	// Capabilities are UI-facing feature chips (tools, json_mode, ...).
	// Derived from the fields below when the plugin does not set them.
	// Modalities stay out: they render in their own column.
	Capabilities []string `json:"capabilities,omitempty"`

	InputModalities     []string        `json:"input_modalities,omitempty"`
	OutputModalities    []string        `json:"output_modalities,omitempty"`
	SupportedParameters []string        `json:"supported_parameters,omitempty"`
	Reasoning           *ModelReasoning `json:"reasoning,omitempty"`

	// Endpoints lists the served endpoint identifiers (Endpoint* constants).
	// Empty means chat/completions only.
	Endpoints []string `json:"endpoints,omitempty"`

	// Streaming is false for a model that cannot stream chat. A pointer
	// because absent must mean streaming works: legacy cards never set it.
	Streaming *bool `json:"streaming,omitempty"`
	// MaxMessages caps the chat messages of one request, system messages
	// included. Zero means no cap.
	MaxMessages int64 `json:"max_messages,omitempty"`

	// Rank anchors a model the global ranking does not know.
	Rank *RankAnchor `json:"rank,omitempty"`
	// Pricing holds the list prices of the model.
	Pricing *ModelPricing `json:"pricing,omitempty"`
	// MeterGroup names the meter group the model draws from.
	MeterGroup string `json:"meter_group,omitempty"`
	// CredentialCount is how many credentials list the model, for
	// providers with a catalog per credential. Zero means every credential.
	CredentialCount int `json:"credential_count,omitempty"`
}

// RankAnchor places a model next to one the global ranking knows. Exactly
// one field is set.
type RankAnchor struct {
	Like   string `json:"like,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// PriceTier holds prices for prompts above a token count.
type PriceTier struct {
	Above       int64    `json:"above"`
	Input       *float64 `json:"input,omitempty"`
	Output      *float64 `json:"output,omitempty"`
	CachedInput *float64 `json:"cached_input,omitempty"`
	CacheWrite  *float64 `json:"cache_write,omitempty"`
}

// ModelPricing are the list prices of a model, per 1M tokens unless noted,
// in Currency.
type ModelPricing struct {
	Currency    string      `json:"currency"`
	Input       *float64    `json:"input,omitempty"`
	Output      *float64    `json:"output,omitempty"`
	CachedInput *float64    `json:"cached_input,omitempty"`
	CacheWrite  *float64    `json:"cache_write,omitempty"`
	AudioInput  *float64    `json:"audio_input,omitempty"`
	AudioOutput *float64    `json:"audio_output,omitempty"`
	Request     *float64    `json:"request,omitempty"`
	ImageOutput *float64    `json:"image_output,omitempty"`
	Second      *float64    `json:"second,omitempty"`
	Tiers       []PriceTier `json:"tiers,omitempty"`
}

// SupportsStreaming reports whether the model streams chat. A card that
// does not say streams.
func (m *ModelInfo) SupportsStreaming() bool {
	return m.Streaming == nil || *m.Streaming
}

// ModelArchitecture carries OpenRouter-style modality details on a model card.
type ModelArchitecture struct {
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	Modality         string   `json:"modality,omitempty"`
}

// ModelEntry is one /v1/models card: OpenAI canonical fields plus the
// OpenRouter-style extension set.
type ModelEntry struct {
	ID                  string             `json:"id"`
	Object              string             `json:"object"`
	Created             int64              `json:"created"`
	OwnedBy             string             `json:"owned_by"`
	Name                string             `json:"name,omitempty"`
	Description         string             `json:"description,omitempty"`
	ContextLength       int64              `json:"context_length,omitempty"`
	MaxCompletionTokens int64              `json:"max_completion_tokens,omitempty"`
	Architecture        *ModelArchitecture `json:"architecture,omitempty"`
	Reasoning           *ModelReasoning    `json:"reasoning,omitempty"`
	SupportedParameters []string           `json:"supported_parameters,omitempty"`
	Capabilities        []string           `json:"capabilities,omitempty"`
}

// ModelListResponse is the GET /v1/models wire response.
type ModelListResponse struct {
	Object string       `json:"object"`
	Data   []ModelEntry `json:"data"`
}

// AnthropicModelEntry is one model card in the Anthropic models shape.
type AnthropicModelEntry struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

// AnthropicModelListResponse is the Anthropic GET /v1/models wire response.
type AnthropicModelListResponse struct {
	Data    []AnthropicModelEntry `json:"data"`
	HasMore bool                  `json:"has_more"`
	FirstID *string               `json:"first_id"`
	LastID  *string               `json:"last_id"`
}

// JoinModalities renders OpenRouter-style modality strings:
// ["text","image"] -> "text+image".
func JoinModalities(mods []string) string {
	return strings.Join(mods, "+")
}

// Endpoint identifiers listed in ModelInfo.Endpoints. The router rejects a
// request when the resolved model declares Endpoints and the target endpoint
// is absent; an empty Endpoints list means chat/completions only (legacy
// plugins predate the field).
const (
	EndpointChatCompletions    = "chat/completions"
	EndpointAudioTranscription = "audio/transcriptions"
	EndpointAudioTranslation   = "audio/translations"
	EndpointAudioSpeech        = "audio/speech"
	EndpointImagesGenerations  = "images/generations"
	EndpointEmbeddings         = "embeddings"
	EndpointVideos             = "videos"
	// EndpointModerations names the moderation capability in model cards.
	// Request gates key on EndpointChatCompletions (every moderation
	// request names a chat-serving model); the backend capability
	// pre-check (moderate handler) decides support.
	EndpointModerations = "moderations"
	// EndpointResponses names the responses capability in model cards.
	// Responses, conversations, assistants, threads and runs execute on
	// the chat pipeline, so request gates key on
	// EndpointChatCompletions, exactly like POST /v1/messages.
	EndpointResponses = "responses"
)

// Probe endpoints name the capability a check_model probe exercises.
const (
	ProbeChat          = "chat"
	ProbeVision        = "vision"
	ProbeSpeech        = "speech"
	ProbeTranscription = "transcription"
	ProbeImage         = "image"
	ProbeEmbeddings    = "embeddings"
	ProbeVideo         = "video"
)

// ProbeEndpoint picks the probe endpoint that proves the model works: chat
// first (vision when it takes images), then the model's main media endpoint.
func (m *ModelInfo) ProbeEndpoint() string {
	switch {
	case len(m.Endpoints) == 0:
		return ProbeChat
	case m.SupportsEndpoint(EndpointChatCompletions):
		if slices.Contains(m.InputModalities, "image") {
			return ProbeVision
		}
		return ProbeChat
	case m.SupportsEndpoint(EndpointAudioSpeech):
		return ProbeSpeech
	case m.SupportsEndpoint(EndpointEmbeddings):
		return ProbeEmbeddings
	case m.SupportsEndpoint(EndpointImagesGenerations):
		return ProbeImage
	case m.SupportsEndpoint(EndpointAudioTranscription):
		return ProbeTranscription
	case m.SupportsEndpoint(EndpointVideos):
		return ProbeVideo
	default:
		return ProbeChat
	}
}

// SupportsEndpoint reports whether the model serves endpoint. Empty
// Endpoints implies chat/completions only.
func (m *ModelInfo) SupportsEndpoint(endpoint string) bool {
	if len(m.Endpoints) == 0 {
		return endpoint == EndpointChatCompletions
	}
	for _, e := range m.Endpoints {
		if e == endpoint {
			return true
		}
	}
	return false
}

// ─────────────────────────────────────────────
// Audio transcription/translation wire types
// ─────────────────────────────────────────────

// TranscriptionRequest is the parsed multipart body of the transcription or
// translation endpoint. File holds the raw audio bytes.
type TranscriptionRequest struct {
	Task                   string // transcribe or translate
	Model                  ModelId
	File                   []byte
	FileName               string
	ContentType            string
	Language               string
	Prompt                 string
	ResponseFormat         string // json (default), text, srt, verbose_json, vtt
	Temperature            *float64
	TimestampGranularities []string // word, segment
}

// TranscriptionResponse is the normalized plugin return: the OpenAI
// verbose_json shape. The router renders the client-facing response_format
// from these fields. Task echoes the requested task (transcribe/translate)
// when the edge set one.
type TranscriptionResponse struct {
	Text     string                 `json:"text"`
	Language string                 `json:"language,omitempty"`
	Duration float64                `json:"duration,omitempty"`
	Segments []TranscriptionSegment `json:"segments,omitempty"`
	Words    []TranscriptionWord    `json:"words,omitempty"`
	Task     *string                `json:"task,omitempty"`
}

type TranscriptionSegment struct {
	ID               int     `json:"id"`
	Seek             int     `json:"seek,omitempty"`
	Start            float64 `json:"start"`
	End              float64 `json:"end"`
	Text             string  `json:"text"`
	Tokens           []int   `json:"tokens,omitempty"`
	Temperature      float64 `json:"temperature,omitempty"`
	AvgLogprob       float64 `json:"avg_logprob,omitempty"`
	CompressionRatio float64 `json:"compression_ratio,omitempty"`
	NoSpeechProb     float64 `json:"no_speech_prob,omitempty"`
}

type TranscriptionWord struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func srtTimestamp(sec float64, sep byte) string {
	if sec < 0 {
		sec = 0
	}
	ms := int64(sec*1000 + 0.5)
	h := ms / 3600000
	m := (ms % 3600000) / 60000
	s := (ms % 60000) / 1000
	rem := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", h, m, s, sep, rem)
}

// SRT renders segments as a SubRip subtitle document.
func (r *TranscriptionResponse) SRT() string {
	var builder strings.Builder
	for i, seg := range r.Segments {
		fmt.Fprintf(&builder, "%d\n%s --> %s\n%s\n\n",
			i+1, srtTimestamp(seg.Start, ','), srtTimestamp(seg.End, ','), strings.TrimSpace(seg.Text))
	}
	return builder.String()
}

// VTT renders segments as a WebVTT subtitle document.
func (r *TranscriptionResponse) VTT() string {
	var builder strings.Builder
	builder.WriteString("WEBVTT\n\n")
	for _, seg := range r.Segments {
		fmt.Fprintf(&builder, "%s --> %s\n%s\n\n",
			srtTimestamp(seg.Start, '.'), srtTimestamp(seg.End, '.'), strings.TrimSpace(seg.Text))
	}
	return builder.String()
}

// ─────────────────────────────────────────────
// Text-to-speech wire types (POST /v1/audio/speech)
// ─────────────────────────────────────────────

// SpeechRequest is the parsed body of POST /v1/audio/speech.
type SpeechRequest struct {
	Model          ModelId  `json:"model"`
	Input          string   `json:"input"`
	Voice          string   `json:"voice"`
	ResponseFormat string   `json:"response_format,omitempty"` // mp3 (default), opus, aac, flac, wav, pcm
	Speed          *float64 `json:"speed,omitempty"`
	Instructions   string   `json:"instructions,omitempty"`
}

// SpeechResponse is the normalized plugin return: raw audio bytes plus the
// format they are encoded in. The router serves the bytes with the matching
// Content-Type; no transcoding happens inside the router.
type SpeechResponse struct {
	Audio  []byte
	Format string // mp3, opus, aac, flac, wav, pcm
	// Body streams the audio from the upstream instead of Audio. The
	// router copies it to the client and closes it.
	Body io.ReadCloser
}

// SpeechContentType maps a speech format to its wire Content-Type.
func SpeechContentType(format string) string {
	switch format {
	case "mp3":
		return "audio/mpeg"
	case "opus":
		return "audio/opus"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "wav":
		return "audio/wav"
	case "pcm":
		return "audio/L16; rate=24000"
	default:
		return "application/octet-stream"
	}
}

// ─────────────────────────────────────────────
// Image generation wire types (POST /v1/images/generations)
// ─────────────────────────────────────────────

// ImageGenerationRequest is the parsed body of POST /v1/images/generations
// and, with edit fields set, of POST /v1/images/edits and POST
// /v1/images/variations. ImageB64/MaskB64 carry the multipart uploads as
// base64 (never serialized to clients); plugins that predate them ignore
// the extra table fields.
type ImageGenerationRequest struct {
	Model          ModelId `json:"model"`
	Prompt         string  `json:"prompt"`
	N              int     `json:"n,omitempty"`
	Size           string  `json:"size,omitempty"`
	Quality        string  `json:"quality,omitempty"`
	Style          string  `json:"style,omitempty"`
	ResponseFormat string  `json:"response_format,omitempty"` // url or b64_json
	// ImageB64 holds the base64 source image for edits/variations.
	ImageB64 string `json:"image_b64,omitempty"`
	// ImageName carries the uploaded file name for logging only.
	ImageName string `json:"image_name,omitempty"`
	// MaskB64 holds the base64 edit mask (edits only).
	MaskB64 string `json:"mask_b64,omitempty"`
}

// ImageGenerationResponse is the normalized plugin return and the client
// wire response: the OpenAI images shape.
type ImageGenerationResponse struct {
	Created int64       `json:"created"`
	Data    []ImageData `json:"data"`
}

type ImageData struct {
	URL           string `json:"url,omitempty"`
	B64JSON       string `json:"b64_json,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ─────────────────────────────────────────────
// Embeddings wire types (POST /v1/embeddings)
// ─────────────────────────────────────────────

// EmbeddingsRequest is the parsed body of POST /v1/embeddings. Input is
// normalized to a list of strings at the edge: OpenAI accepts a single
// string, a list of strings, or token arrays; token arrays are decoded by
// clients upstream of this router and are refused here.
//
// Alias fields translate derivative clients: OutputDimension (Mistral
// `output_dimension`), OutputDtype (accepted, plugins always return float
// vectors), Truncate (accepted, inputs are used whole). NormalizeAliases
// folds OutputDimension into Dimensions.
type EmbeddingsRequest struct {
	Model          ModelId  `json:"model"`
	Input          []string `json:"input,omitempty"`
	EncodingFormat string   `json:"encoding_format,omitempty"` // float (default) or base64
	Dimensions     int      `json:"dimensions,omitempty"`
	// OutputDimension is the Mistral alias for Dimensions.
	OutputDimension int `json:"output_dimension,omitempty"`
	// OutputDtype is accepted and documented; vectors stay float32.
	OutputDtype string `json:"output_dtype,omitempty"`
	// Truncate is accepted; over-long inputs are embedded whole.
	Truncate any `json:"truncate,omitempty"`
}

// NormalizeAliases folds the output_dimension alias into Dimensions.
func (r *EmbeddingsRequest) NormalizeAliases() {
	if r.Dimensions == 0 && r.OutputDimension != 0 {
		r.Dimensions = r.OutputDimension
	}
}

// embeddingsRequestJSON decodes the polymorphic OpenAI input field.
func (r *EmbeddingsRequest) UnmarshalJSON(raw []byte) error {
	var probe struct {
		Model           ModelId         `json:"model"`
		Input           json.RawMessage `json:"input"`
		EncodingFormat  string          `json:"encoding_format,omitempty"`
		Dimensions      int             `json:"dimensions,omitempty"`
		OutputDimension int             `json:"output_dimension,omitempty"`
		OutputDtype     string          `json:"output_dtype,omitempty"`
		Truncate        any             `json:"truncate,omitempty"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return err
	}
	r.Model = probe.Model
	r.EncodingFormat = probe.EncodingFormat
	r.Dimensions = probe.Dimensions
	r.OutputDimension = probe.OutputDimension
	r.OutputDtype = probe.OutputDtype
	r.Truncate = probe.Truncate
	r.NormalizeAliases()
	if len(probe.Input) == 0 {
		return fmt.Errorf("missing required field 'input'")
	}
	var single string
	if err := json.Unmarshal(probe.Input, &single); err == nil {
		r.Input = []string{single}
		return nil
	}
	var list []string
	if err := json.Unmarshal(probe.Input, &list); err == nil {
		r.Input = list
		return nil
	}
	return fmt.Errorf("input must be a string or an array of strings")
}

// EmbeddingsResponse is the normalized plugin return and the client wire
// response. Plugins always return float vectors; the edge renders
// encoding_format=base64 from them.
type EmbeddingsResponse struct {
	Data  []Embedding      `json:"data"`
	Model string           `json:"model"`
	Usage *EmbeddingsUsage `json:"usage,omitempty"`
}

type Embedding struct {
	Index int `json:"index"`
	// Object is always "embedding" on the wire; Values holds the float
	// vector, B64Values the base64 float32-LE rendering (exactly one is
	// set when marshaled). Custom MarshalJSON/UnmarshalJSON own the wire
	// mapping; these tags serve the spec generator only.
	Object    string    `json:"object,omitempty" example:"embedding"`
	Values    []float64 `json:"embedding,omitempty"`
	B64Values string    `json:"-"`
}

// UnmarshalJSON accepts the plugin-side embedding entry: the OpenAI
// {index, embedding:[...]} shape with float values.
func (e *Embedding) UnmarshalJSON(raw []byte) error {
	var wire struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	e.Index = wire.Index
	e.Values = wire.Embedding
	return nil
}

// MarshalJSON renders one embedding entry in the OpenAI shape: float array
// by default, base64 float32-LE when the client asked for base64.
func (e Embedding) MarshalJSON() ([]byte, error) {
	type wire struct {
		Object    string `json:"object"`
		Index     int    `json:"index"`
		Embedding any    `json:"embedding"`
	}
	out := wire{Object: "embedding", Index: e.Index}
	if e.B64Values != "" {
		out.Embedding = e.B64Values
	} else {
		out.Embedding = e.Values
	}
	return json.Marshal(out)
}

type EmbeddingsUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// EmbeddingBase64 encodes a float vector as base64 float32 little-endian,
// the OpenAI encoding_format=base64 wire form.
func EmbeddingBase64(values []float64) string {
	buf := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(float32(v)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// ─────────────────────────────────────────────
// Video generation wire types (OpenRouter-compatible /v1/videos)
// ─────────────────────────────────────────────

// Video statuses carried by VideoGenerationResponse.Status.
const (
	VideoStatusPending    = "pending"
	VideoStatusInProgress = "in_progress"
	VideoStatusCompleted  = "completed"
	VideoStatusFailed     = "failed"
	VideoStatusCancelled  = "cancelled"
	VideoStatusExpired    = "expired"
)

// ValidVideoStatus reports whether status is a known video job status.
func ValidVideoStatus(status string) bool {
	switch status {
	case VideoStatusPending, VideoStatusInProgress, VideoStatusCompleted,
		VideoStatusFailed, VideoStatusCancelled, VideoStatusExpired:
		return true
	}
	return false
}

// VideoReferenceURL is the `{url}` object of one video reference asset.
type VideoReferenceURL struct {
	URL string `json:"url,omitempty"`
}

// VideoFrameImage pins one image as the first or last frame of the
// generated video. FrameType is `first_frame` or `last_frame`.
type VideoFrameImage struct {
	Type      string             `json:"type,omitempty"`
	ImageURL  *VideoReferenceURL `json:"image_url,omitempty"`
	FrameType string             `json:"frame_type,omitempty"`
}

// VideoInputReference is one reference asset guiding video generation.
// Exactly one of ImageURL, AudioURL, VideoURL is set; Type names it
// (`image_url`, `audio_url`, `video_url`).
type VideoInputReference struct {
	Type     string             `json:"type,omitempty"`
	ImageURL *VideoReferenceURL `json:"image_url,omitempty"`
	AudioURL *VideoReferenceURL `json:"audio_url,omitempty"`
	VideoURL *VideoReferenceURL `json:"video_url,omitempty"`
}

// VideoGenerationRequest is the parsed body of POST /v1/videos.
type VideoGenerationRequest struct {
	Model           ModelId               `json:"model"`
	Prompt          string                `json:"prompt,omitempty"`
	Duration        int                   `json:"duration,omitempty"`
	Resolution      string                `json:"resolution,omitempty"`
	AspectRatio     string                `json:"aspect_ratio,omitempty"`
	Size            string                `json:"size,omitempty"`
	Seed            *int64                `json:"seed,omitempty"`
	GenerateAudio   *bool                 `json:"generate_audio,omitempty"`
	FrameImages     []VideoFrameImage     `json:"frame_images,omitempty"`
	InputReferences []VideoInputReference `json:"input_references,omitempty"`
	PreviousJobID   string                `json:"previous_job_id,omitempty"`
	CallbackURL     string                `json:"callback_url,omitempty"`
	ProviderOptions map[string]any        `json:"provider,omitempty"`
	User            string                `json:"user,omitempty"`
	SessionID       string                `json:"session_id,omitempty"`
}

// VideoGenerationUsage carries cost metadata of a completed video job.
type VideoGenerationUsage struct {
	Cost   *float64 `json:"cost,omitempty"`
	IsBYOK bool     `json:"is_byok,omitempty"`
}

// VideoGenerationResponse is the submit/poll wire shape: the OpenRouter
// video generation response. On submit the router returns 202 with the
// router-local ID and polling URL; on poll the same shape carries the
// terminal state, unsigned download URLs and usage.
type VideoGenerationResponse struct {
	ID           string                `json:"id"`
	PollingURL   string                `json:"polling_url"`
	Status       string                `json:"status"`
	GenerationID string                `json:"generation_id,omitempty"`
	UnsignedURLs []string              `json:"unsigned_urls,omitempty"`
	Usage        *VideoGenerationUsage `json:"usage,omitempty"`
	Error        string                `json:"error,omitempty"`
}

// VideoContentResponse is the normalized plugin return for one video
// content fetch: raw video bytes plus their media type. The router serves
// the bytes with the matching Content-Type; no transcoding happens inside
// the router.
type VideoContentResponse struct {
	Video       []byte
	ContentType string
	// Body streams the video from the upstream instead of Video. The
	// router copies it to the client and closes it.
	Body io.ReadCloser
}

// VideoContentType defaults empty content types to video/mp4.
func VideoContentType(contentType string) string {
	if strings.TrimSpace(contentType) == "" {
		return "video/mp4"
	}
	return contentType
}

// VideoUpscaleRange bounds the supported upscale factor of a video
// upscaling model.
type VideoUpscaleRange struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

// VideoModel describes one entry of GET /v1/videos/models: the OpenRouter
// video model card. Capability fields stay nil when the backend does not
// report them.
type VideoModel struct {
	ID                           string             `json:"id"`
	CanonicalSlug                string             `json:"canonical_slug"`
	Name                         string             `json:"name"`
	Created                      int64              `json:"created"`
	Description                  string             `json:"description,omitempty"`
	SupportedResolutions         []string           `json:"supported_resolutions"`
	SupportedAspectRatios        []string           `json:"supported_aspect_ratios"`
	SupportedSizes               []string           `json:"supported_sizes"`
	SupportedDurations           []int              `json:"supported_durations"`
	SupportedFrameImages         []string           `json:"supported_frame_images"`
	UpscaleFactor                *VideoUpscaleRange `json:"upscale_factor"`
	Creativity                   []int              `json:"creativity"`
	GenerateAudio                *bool              `json:"generate_audio"`
	Seed                         *bool              `json:"seed"`
	AllowedPassthroughParameters []string           `json:"allowed_passthrough_parameters"`
}

// VideoModelsListResponse is the wire shape of GET /v1/videos/models.
type VideoModelsListResponse struct {
	Data []VideoModel `json:"data"`
}

// VideoJob persists one router-side video generation job: the local ID
// handed to the client plus the upstream job it polls. Model is the
// original request model (token authorization on every poll); BackendModel
// is the model polled upstream (differs for virtual fan-out winners).
type VideoJob struct {
	ID            string  `json:"id"`
	Model         ModelId `json:"model"`
	BackendModel  ModelId `json:"backend_model"`
	ProviderID    string  `json:"provider_id"`
	TypeKey       string  `json:"type_key"`
	UpstreamJobID string  `json:"upstream_job_id"`
	// NetworkID, NodeID and ShareID name the peer offer that runs the job.
	// Empty for jobs this router runs itself.
	NetworkID string `json:"network_id,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	ShareID   string `json:"share_id,omitempty"`
	// Seconds is the requested length, or 0 when the client named none.
	Seconds   int       `json:"seconds,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NewVideoJobID mints a router-local video job ID in the OpenRouter
// `gen-vid-<timestamp>-<20 alphanumerics>` format.
func NewVideoJobID(now time.Time) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	suffix := make([]byte, 20)
	if _, err := rand.Read(suffix); err != nil {
		for i := range suffix {
			suffix[i] = alphabet[int(now.UnixNano()+int64(i))%len(alphabet)]
		}
		return fmt.Sprintf("gen-vid-%d-%s", now.Unix(), string(suffix))
	}
	for i := range suffix {
		suffix[i] = alphabet[int(suffix[i])%len(alphabet)]
	}
	return fmt.Sprintf("gen-vid-%d-%s", now.Unix(), string(suffix))
}

// DeriveCapabilities fills Capabilities from the OpenRouter-style fields.
// Explicit plugin-provided capabilities win.
func (m *ModelInfo) DeriveCapabilities() {
	if len(m.Capabilities) > 0 {
		return
	}
	has := func(list []string, v string) bool {
		for _, x := range list {
			if x == v {
				return true
			}
		}
		return false
	}
	var caps []string
	if has(m.SupportedParameters, "tools") {
		caps = append(caps, "tools")
	}
	if has(m.SupportedParameters, "response_format") {
		caps = append(caps, "json_mode")
	}
	if has(m.SupportedParameters, "structured_outputs") {
		caps = append(caps, "structured_outputs")
	}
	if m.Reasoning != nil {
		caps = append(caps, "reasoning")
	}
	m.Capabilities = caps
}

// ModelOverride is the per-provider admin override for a single model:
// disable from routing, hide from API model listings, register a custom
// model the upstream does not list, or adjust display metadata.
type ModelOverride struct {
	ProviderID   string   `json:"provider_id"`
	Name         string   `json:"name"`
	Disabled     bool     `json:"disabled,omitempty"`
	Hidden       bool     `json:"hidden,omitempty"`
	Custom       bool     `json:"custom,omitempty"`
	DisplayName  string   `json:"display_name,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	// InputModalities and OutputModalities hold probe-verified modalities,
	// keyed by full model id. Applied over upstream data when non-empty.
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
}

// ─────────────────────────────────────────────
// Provider errors (contract 0.7.0)
// ─────────────────────────────────────────────

// ProviderError is the terminal error a plugin returns when its own
// retries are exhausted. The shape mirrors the OpenAI error object:
// a human message plus a wire code. Routing never inspects anything
// else, except the optional response Headers map, which the HTTP layer
// renders through its allow-list (Retry-After today). Headers never
// reach JSON envelopes or stored records.
type ProviderError struct {
	StatusCode int
	Message    string
	Code       string
	Param      string
	Headers    map[string]string `json:"-"`
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("provider error (%d): %s", e.StatusCode, e.Message)
}

// PluginInternalError is a caught Lua failure at the Go/Lua boundary.
type PluginInternalError struct {
	PluginID string
	TypeKey  string
	Cause    string
}

func (e *PluginInternalError) Error() string {
	if e.TypeKey != "" {
		return fmt.Sprintf("plugin %q (type %q) internal error: %s", e.PluginID, e.TypeKey, e.Cause)
	}
	return fmt.Sprintf("plugin %q internal error: %s", e.PluginID, e.Cause)
}

// ─────────────────────────────────────────────
// Router Tokens
// ─────────────────────────────────────────────

// RouterToken is an opaque bearer token issued by llm-router itself.
type RouterToken struct {
	ID        string      `json:"id" example:"token123"`
	Name      string      `json:"name" example:"Production API Token"`
	Token     string      `json:"token,omitempty" example:"llmr_abc123def456"`
	TokenHash string      `json:"token_hash,omitempty"`
	Rules     AccessRules `json:"rules"`
	CreatedAt time.Time   `json:"created_at" example:"2026-05-04T15:00:00Z"`
}

// Grant is the access a routed request runs under. A router token or the
// shares of a network produce one. The router evaluates only Rules; the
// subject names who the access belongs to for logs and metrics. A nil grant
// means unrestricted and belongs to the admin listener alone.
type Grant struct {
	Subject   GrantSubject
	SubjectID string
	Rules     AccessRules
}

// GrantSubject names the kind of owner behind a Grant.
type GrantSubject string

const (
	// GrantSubjectToken is a router token presented by a client.
	GrantSubjectToken GrantSubject = "token"
	// GrantSubjectNetwork is the shares this router offers to a network,
	// used for requests that peers of that network send.
	GrantSubjectNetwork GrantSubject = "network"
)

// Grant returns the access of the token.
func (t *RouterToken) Grant() *Grant {
	return &Grant{Subject: GrantSubjectToken, SubjectID: t.ID, Rules: t.Rules}
}

// TokenID returns the subject id of a token grant and "" for every other
// grant, nil included: metrics and logs keyed by token stay empty otherwise.
func (g *Grant) TokenID() string {
	if g == nil || g.Subject != GrantSubjectToken {
		return ""
	}
	return g.SubjectID
}

// LogAttribute names the grant for log records: token_id for tokens,
// network_id for networks. A nil grant logs an empty token_id, so callers
// always emit the key.
func (g *Grant) LogAttribute() slog.Attr {
	if g != nil && g.Subject == GrantSubjectNetwork {
		return slog.String("network_id", g.SubjectID)
	}
	return slog.String("token_id", g.TokenID())
}

// AccessRules constrains which providers, models and credentials a grant
// may use.
type AccessRules struct {
	AllowedProviders    []string  `json:"allowed_providers"`
	AllowAllProviders   bool      `json:"allow_all_providers"`
	AllowedModels       []ModelId `json:"allowed_models"`
	AllowAllModels      bool      `json:"allow_all_models"`
	AllowedCredentials  []string  `json:"allowed_credentials"`
	AllowAllCredentials bool      `json:"allow_all_credentials"`
	// CredentialScopes grants credential access per provider: All covers
	// every current and future key of the provider, CredentialIDs pins
	// specific keys. Scopes union with the legacy flat credential fields.
	CredentialScopes []CredentialScope `json:"credential_scopes,omitempty"`
}

// CredentialScope grants a token access to credentials of one provider.
type CredentialScope struct {
	ProviderID    string   `json:"provider_id"`
	All           bool     `json:"all"`
	CredentialIDs []string `json:"credential_ids,omitempty"`
}

// AllowsProvider reports whether the token may use the given provider.
func (r AccessRules) AllowsProvider(providerID string) bool {
	if r.AllowAllProviders {
		return true
	}
	if len(r.AllowedProviders) == 0 {
		return false
	}
	for _, id := range r.AllowedProviders {
		if id == providerID {
			return true
		}
	}
	return false
}

// AllowsCredential reports whether the token may use the given credential
// of the given provider. Scopes union with the legacy flat fields: either
// source granting access allows the credential.
func (r AccessRules) AllowsCredential(providerID, credentialID string) bool {
	if r.AllowAllCredentials {
		return true
	}
	for _, scope := range r.CredentialScopes {
		if scope.ProviderID != providerID {
			continue
		}
		if scope.All {
			return true
		}
		for _, id := range scope.CredentialIDs {
			if id == credentialID {
				return true
			}
		}
	}
	if len(r.AllowedCredentials) == 0 {
		return false
	}
	for _, id := range r.AllowedCredentials {
		if id == credentialID {
			return true
		}
	}
	return false
}

// Allows reports whether the token may request the given model.
func (r AccessRules) Allows(model ModelId) bool {
	providerID, _, err := model.Parse()
	if err != nil {
		return false
	}
	if !r.AllowsProvider(providerID) {
		return false
	}
	if r.AllowAllModels {
		return true
	}
	if len(r.AllowedModels) == 0 {
		return false
	}
	for _, m := range r.AllowedModels {
		if m == model {
			return true
		}
	}
	return false
}

// ─────────────────────────────────────────────
// Providers — unified ProviderInstance
// ─────────────────────────────────────────────

// Who disabled a provider or credential. Single source of truth for
// DisabledBy comparisons across credential, provider, and healthcheck.
const (
	DisabledByAdmin       = "admin"
	DisabledByPlugin      = "plugin"
	DisabledByHealthcheck = "healthcheck"
)

// Provider type keys the router serves itself. Plugins cannot declare them.
const (
	ProviderTypeCustom  = "custom"
	ProviderTypeVirtual = "virtual"
	ProviderTypeNetwork = "network"
)

// BuiltinProviderType reports whether the router owns a provider type key.
func BuiltinProviderType(typeKey string) bool {
	return typeKey == ProviderTypeCustom || typeKey == ProviderTypeVirtual || typeKey == ProviderTypeNetwork
}

// ProviderInstance is the single persisted provider record for every type:
// lua-plugin type keys and the built-in ones.
type ProviderInstance struct {
	ID           string         `json:"id" example:"opencode-zen"`
	Name         string         `json:"name" example:"OpenCode Zen"`
	TypeKey      string         `json:"type_key" example:"opencode-zen"`
	Qualifier    string         `json:"qualifier" example:""`
	Config       map[string]any `json:"config"`
	IconURL      string         `json:"icon_url" example:"https://cdn.example.com/openai.svg"`
	IsUIReadonly bool           `json:"is_ui_readonly"`
	IsUIHidden   bool           `json:"is_ui_hidden"`
	// Disabled takes the provider out of routing and model listings.
	// Settings and discovery keep working.
	Disabled bool `json:"disabled,omitempty"`
	// DisabledBy names who disabled the provider: DisabledByAdmin
	// (dashboard PUT). Empty when enabled.
	DisabledBy string `json:"disabled_by,omitempty"`
	// DisabledReason carries the admin note.
	DisabledReason string `json:"disabled_reason,omitempty"`
	// DisabledAt marks when the provider was disabled. Nil when enabled.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
	// MigratedVersion is the plugin version the provider data migrated to.
	MigratedVersion string `json:"-"`
	// Migrating holds requests while data migrations run or after one
	// failed.
	Migrating        bool      `json:"migrating,omitempty"`
	MigrationFailure string    `json:"migration_failure,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// BaseURL returns Config["base_url"] for OpenAI-compatible providers.
func (p *ProviderInstance) BaseURL() string {
	if p == nil || p.Config == nil {
		return ""
	}
	s, _ := p.Config["base_url"].(string)
	return s
}

// NormalizeBaseURL trims raw and requires an http(s) URL without a trailing
// slash. Single source of truth for base_url validation across provider
// CRUD and the custom backend.
func NormalizeBaseURL(raw string) (string, error) {
	baseURL := strings.TrimSpace(raw)
	if baseURL == "" {
		return "", fmt.Errorf("base_url is required for custom providers")
	}
	if !strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://") {
		return "", fmt.Errorf("base_url must be a valid HTTP/HTTPS URL")
	}
	return strings.TrimSuffix(baseURL, "/"), nil
}

// ProviderStats holds aggregated statistics for a provider.
type ProviderStats struct {
	// EnabledModelCount counts the cached models the operator has not disabled.
	EnabledModelCount int `json:"enabled_model_count" example:"5"`
	CredentialCount   int `json:"credential_count" example:"2"`
}

// ProviderInstanceCreateRequest is the create body for custom providers.
// TypeKey must be "custom"; Qualifier is ignored by the dashboard handler
// and kept only for backward compatibility with older clients.
type ProviderInstanceCreateRequest struct {
	Name      string         `json:"name"`
	TypeKey   string         `json:"type_key"`
	Qualifier string         `json:"qualifier"`
	Config    map[string]any `json:"config"`
	IconURL   string         `json:"icon_url"`
}

// ProviderInstanceUpdateRequest is the generic update body.
type ProviderInstanceUpdateRequest struct {
	Name     string         `json:"name"`
	Config   map[string]any `json:"config"`
	IconURL  string         `json:"icon_url"`
	Disabled *bool          `json:"disabled"`
}

// ─────────────────────────────────────────────
// Credentials
// ─────────────────────────────────────────────

// Credential holds provider-specific authentication data.
// Data is a flexible map to support any auth scheme, including
// non-string values such as expiry timestamps.
type Credential struct {
	ID         string         `json:"id"`
	ProviderID string         `json:"provider_id"`
	Label      string         `json:"label"`
	Data       map[string]any `json:"data"`
	ExpiresAt  *time.Time     `json:"expires_at,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	// Renewable marks a credential whose provider declares
	// credentials.refresh. The credential service sets it on load.
	Renewable bool `json:"-"`

	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	RequestCount int64      `json:"request_count"`
	SuccessCount int64      `json:"success_count"`
	FailureCount int64      `json:"failure_count"`

	// Disabled excludes the credential from routing and fallthrough.
	Disabled bool `json:"disabled,omitempty"`
	// DisabledBy names who disabled the credential: DisabledByAdmin.
	// Empty when enabled.
	DisabledBy string `json:"disabled_by,omitempty"`
	// DisabledReason carries the human reason (admin note).
	DisabledReason string `json:"disabled_reason,omitempty"`
	// DisabledAt marks when the credential was disabled. Nil when enabled.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
	// Order is the admin-defined pool position (1-based). 0 means unordered:
	// unordered credentials sort after ordered ones by computed priority.
	Order int `json:"order,omitempty"`
	// StatusJSON is the plugin status line, decoded by the plugin service.
	StatusJSON string `json:"-"`
	// Billing is how requests on the credential are paid: metered,
	// prepaid, free or subscription. Empty means the kind the plugin
	// declares for its credentials.
	Billing string `json:"billing"`
	// MigratedVersion is the last data migration step the credential
	// passed.
	MigratedVersion string `json:"-"`
}

// OrphanCredential is a stored credential whose provider instance no longer
// exists (for example, after uninstalling its plugin). Secret data is omitted.
type OrphanCredential struct {
	ID           string     `json:"id"`
	ProviderID   string     `json:"provider_id"`
	Label        string     `json:"label"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	RequestCount int64      `json:"request_count"`
}

// IsExpired reports whether the credential is past its expiry time and its
// provider cannot renew it. ExpiresAt is the expiry of the current token: a
// provider with credentials.refresh renews the token on the next use, so
// its credential never expires.
func (c *Credential) IsExpired() bool {
	if c.ExpiresAt == nil || c.Renewable {
		return false
	}
	return time.Now().After(*c.ExpiresAt)
}

// ExpiresIn returns the duration until expiry (negative if already expired).
func (c *Credential) ExpiresIn() time.Duration {
	if c.ExpiresAt == nil {
		return 0
	}
	return time.Until(*c.ExpiresAt)
}

// Priority returns the selection priority for this credential: unused
// first, then used, expired last. Limit state lives in the exhausted store,
// never on the credential.
func (c *Credential) Priority() int {
	if c.IsExpired() {
		return 2
	}
	if c.LastUsedAt == nil {
		return 0
	}
	return 1
}

// IncrementUsage updates usage statistics after a request.
func (c *Credential) IncrementUsage(success bool) {
	now := time.Now()
	c.LastUsedAt = &now
	c.RequestCount++
	if success {
		c.SuccessCount++
	} else {
		c.FailureCount++
	}
}

// DataString returns a string view of a data value for Go adapters
// that only understand string credentials.
func (c *Credential) DataString(key string) string {
	if c == nil || c.Data == nil {
		return ""
	}
	switch v := c.Data[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	case float64:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	case bool:
		if v {
			return "true"
		}
		return "false"
	case nil:
		return ""
	default:
		return ""
	}
}

// ─────────────────────────────────────────────
// OpenAI-compatible wire errors
// ─────────────────────────────────────────────

// OpenAIError wraps error responses in the OpenAI error format.
type OpenAIError struct {
	Error OpenAIErrorBody `json:"error"`
}

type OpenAIErrorBody struct {
	Message string  `json:"message" example:"Invalid request: missing required field 'model'"`
	Type    string  `json:"type" example:"invalid_request_error"`
	Param   *string `json:"param" example:"model"`
	Code    string  `json:"code,omitempty" example:"invalid_request"`
}

// ─────────────────────────────────────────────
// Metrics
// ─────────────────────────────────────────────

// MetricEvent represents a single API request event.
type MetricEvent struct {
	Timestamp    time.Time
	ProviderID   string
	ProviderType string
	Model        ModelId
	TokenID      string
	Duration     time.Duration
	StatusCode   int
	TokensInput  int64
	TokensOutput int64
	// TokensCachedInput and TokensCacheWrite are parts of TokensInput,
	// TokensReasoning is a part of TokensOutput.
	TokensCachedInput int64
	TokensCacheWrite  int64
	TokensReasoning   int64
	Amounts           RequestAmounts
	ErrorType         string
	// Continuation marks amounts that belong to a request counted before,
	// such as a video job that finished later.
	Continuation bool
}

// RequestAmounts is what one request is worth and what it costs the
// operator, in millionths of a US dollar.
type RequestAmounts struct {
	// Priced is false when no price is known: the amounts say nothing then.
	Priced bool
	// Reported marks a value the upstream reported. The router estimated
	// any other value from a price list.
	Reported       bool
	ValueMicroUSD  int64
	ChargeMicroUSD int64
	// OverageMicroUSD is the part of the charge beyond a plan allowance.
	OverageMicroUSD int64
}

// USDFromMicro converts millionths of a US dollar to dollars.
func USDFromMicro(amount int64) float64 { return float64(amount) / 1e6 }

// MetricsFilters for querying metrics.
type MetricsFilters struct {
	ProviderID string  `json:"provider_id"`
	Model      ModelId `json:"model"`
	// Period is the calendar period and Offset how many periods it lies
	// before the current one, as a number of 0 or less.
	Period calendar.Period `json:"period"`
	Offset int             `json:"offset"`
	// From and To select a custom range (YYYY-MM-DD or RFC3339) when set,
	// taking precedence over Period and Offset.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// MetricsPeriod describes the calendar period of a metrics response, so
// clients never compute ranges.
type MetricsPeriod struct {
	Period string    `json:"period" enums:"hour,day,week,month,year,custom" example:"hour"`
	Offset int       `json:"offset" example:"0"`
	From   time.Time `json:"from" example:"2026-05-04T18:00:00Z"`
	To     time.Time `json:"to" example:"2026-05-04T19:00:00Z"`
	Now    time.Time `json:"now" example:"2026-05-04T18:25:00Z"`
	// BinWidth is nominal: a clock change makes a local bin longer or
	// shorter. A bin ends where the next one starts.
	BinWidth string `json:"bin_width" enums:"1m,1h,4h,1d" example:"1m"`
	// TimeZone is an IANA name, or "Local" when the host zone has no known
	// name.
	TimeZone string `json:"time_zone" example:"Europe/Berlin"`
	// UTCOffsetSeconds is the zone's distance from UTC at From.
	UTCOffsetSeconds int    `json:"utc_offset_seconds" example:"7200"`
	WeekStart        string `json:"week_start" example:"monday"`
}

// NewMetricsPeriod describes one span of the router calendar.
func NewMetricsPeriod(zone calendar.Calendar, span calendar.Span, offset int, now time.Time) MetricsPeriod {
	_, utcOffset := span.From.Zone()
	return MetricsPeriod{
		Period: string(span.Period), Offset: offset, From: span.From, To: span.To, Now: now,
		BinWidth: string(span.BinWidth), TimeZone: zone.Location.String(), UTCOffsetSeconds: utcOffset,
		WeekStart: calendar.WeekdayName(zone.WeekStart),
	}
}

// MetricsUsage is per-model usage over a calendar period. Bins cover the
// whole period in time order, empty and future ones included.
type MetricsUsage struct {
	MetricsPeriod
	// Total sums every bin and model.
	Total MetricsCounters   `json:"total"`
	Bins  []MetricsUsageBin `json:"bins"`
}

// MetricsUsageBin is the usage of each model that served requests in one bin.
type MetricsUsageBin struct {
	Start time.Time `json:"start" example:"2026-05-04T18:00:00Z"`
	// Approximate marks counters whose exact time inside the period is
	// unknown, because they were stored in wider buckets.
	Approximate bool                `json:"approximate" example:"false"`
	Models      []MetricsModelUsage `json:"models"`
}

// MetricsModelUsage is the usage of one model.
type MetricsModelUsage struct {
	Model ModelId `json:"model" example:"opencode-zen/gpt-5"`
	MetricsCounters
}

// MetricsCounters are the sums over a set of requests.
type MetricsCounters struct {
	Requests     int64 `json:"requests" example:"42"`
	Errors       int64 `json:"errors" example:"1"`
	TokensInput  int64 `json:"tokens_input" example:"12000"`
	TokensOutput int64 `json:"tokens_output" example:"3500"`
	// TokensCachedInput and TokensCacheWrite are parts of TokensInput,
	// TokensReasoning is a part of TokensOutput.
	TokensCachedInput int64 `json:"tokens_cached_input" example:"8000"`
	TokensCacheWrite  int64 `json:"tokens_cache_write" example:"0"`
	TokensReasoning   int64 `json:"tokens_reasoning" example:"900"`
	// ValueUSD is the list price of the requests. ChargeUSD is what the
	// operator pays, and OverageUSD the part of it beyond a plan allowance.
	ValueUSD   float64 `json:"value_usd" example:"0.42"`
	ChargeUSD  float64 `json:"charge_usd" example:"0.42"`
	OverageUSD float64 `json:"overage_usd" example:"0"`
	// PricedRequests counts the requests the amounts cover. The upstream
	// reported the amount of ReportedRequests, the router estimated the
	// amount of EstimatedRequests.
	PricedRequests    int64 `json:"priced_requests" example:"40"`
	EstimatedRequests int64 `json:"estimated_requests" example:"30"`
	ReportedRequests  int64 `json:"reported_requests" example:"10"`
}

// MetricsLastActivity reports when the newest request happened.
type MetricsLastActivity struct {
	// At is the start of the newest bucket with requests; null when the
	// retention period holds none.
	At *time.Time `json:"at" example:"2026-05-04T19:00:00Z"`
	// Period and Offset name the shortest period that holds At: a current
	// one, else an earlier year. Without activity it is the current hour.
	Period string `json:"period" enums:"hour,day,week,month,year" example:"day"`
	Offset int    `json:"offset" example:"0"`
}

// ─────────────────────────────────────────────
// Proxies (contract 0.7.0)
// ─────────────────────────────────────────────

// ProxyPoolRef is the provider-level proxy selection stored in
// ProviderInstance.Config["proxy"]. Empty pool means direct (no proxy).
// "auto" selects the router free pool, any other name selects a custom pool
// by ID or name.
type ProxyPoolRef struct {
	Pool string `json:"pool,omitempty"`
}

// ProviderProxyConfig holds the normalized provider-level proxy preferences
// stored on ProviderInstance.Config["proxy"].
type ProviderProxyConfig struct {
	Pool             string   `json:"pool,omitempty"`
	Countries        []string `json:"countries,omitempty"`
	Fallback         string   `json:"fallback,omitempty"`
	StickyTTLSeconds int      `json:"sticky_ttl_seconds,omitempty"`
}

// ProviderProxyHints holds static proxy routing preferences declared by a
// provider type in its plugin.provider declaration.
type ProviderProxyHints struct {
	DefaultCountries    []string `json:"default_countries,omitempty"`
	AllowDirectFallback *bool    `json:"allow_direct_fallback,omitempty"`
	AllowAutoPool       *bool    `json:"allow_auto_pool,omitempty"`
}

// AutoPoolAllowed reports whether the type recommends the built-in auto proxy pool.
func (h ProviderProxyHints) AutoPoolAllowed() bool {
	return h.AllowAutoPool == nil || *h.AllowAutoPool
}

// DirectFallbackAllowed reports whether the type allows falling back to direct
// connections when a configured proxy pool is unavailable.
func (h ProviderProxyHints) DirectFallbackAllowed() bool {
	return h.AllowDirectFallback == nil || *h.AllowDirectFallback
}

// MaxProviderStickyTTLSeconds caps per-provider sticky proxy affinity (24 hours).
const MaxProviderStickyTTLSeconds = 86400

// DefaultProxyPool is the pool name for the router free pool.
const DefaultProxyPool = "auto"

// IsAutoProxyPool reports whether pool selects the built-in free proxy pool.
func IsAutoProxyPool(pool string) bool {
	return strings.EqualFold(strings.TrimSpace(pool), DefaultProxyPool)
}

// CredentialAutomationOn reports the provider disable_failed_credentials
// switch: the single master for every non-manual credential disable
// (single probes, detached health checks, plugin shared writes). Absent or
// non-boolean reads off, matching the dashboard default.
func CredentialAutomationOn(providerConfig map[string]any) bool {
	enabled, _ := providerConfig["disable_failed_credentials"].(bool)
	return enabled
}

// ParseProxyPoolRef reads the provider-level proxy pool reference from a
// provider config map.
func ParseProxyPoolRef(providerConfig map[string]any) (ProxyPoolRef, error) {
	if providerConfig == nil {
		return ProxyPoolRef{}, nil
	}
	if _, ok := providerConfig["proxy"].(map[string]any); !ok {
		return ProxyPoolRef{}, nil
	}
	cfg, err := ParseProviderProxyConfig(providerConfig)
	if err != nil {
		return ProxyPoolRef{}, err
	}
	return ProxyPoolRef{Pool: cfg.Pool}, nil
}

// ParseProviderProxyConfig reads and validates provider-level proxy
// preferences from Config["proxy"]. Absent or nil means direct.
func ParseProviderProxyConfig(providerConfig map[string]any) (ProviderProxyConfig, error) {
	var parsed ProviderProxyConfig
	if providerConfig == nil {
		return parsed, nil
	}
	rawVal, exists := providerConfig["proxy"]
	if !exists || rawVal == nil {
		return parsed, nil
	}
	raw, ok := rawVal.(map[string]any)
	if !ok {
		return parsed, fmt.Errorf("proxy config must be an object")
	}
	if p, exists := raw["pool"]; exists && p != nil {
		str, ok := p.(string)
		if !ok {
			return parsed, fmt.Errorf("proxy.pool must be a string")
		}
		parsed.Pool = strings.TrimSpace(str)
		if IsAutoProxyPool(parsed.Pool) {
			parsed.Pool = DefaultProxyPool
		}
	}
	if cVal, exists := raw["countries"]; exists && cVal != nil {
		countries, err := parseISOCountryList(cVal)
		if err != nil {
			return parsed, err
		}
		parsed.Countries = countries
	}
	if fVal, exists := raw["fallback"]; exists && fVal != nil {
		str, ok := fVal.(string)
		if !ok {
			return parsed, fmt.Errorf("proxy.fallback must be a string")
		}
		fallback := strings.ToLower(strings.TrimSpace(str))
		if fallback != "" && fallback != "fail" && fallback != "direct" {
			return parsed, fmt.Errorf("proxy.fallback must be \"fail\" or \"direct\"")
		}
		parsed.Fallback = fallback
	}
	if sVal, exists := raw["sticky_ttl_seconds"]; exists && sVal != nil {
		ttl, err := parseWholeInt(sVal, "proxy.sticky_ttl_seconds")
		if err != nil {
			return parsed, err
		}
		if ttl < 0 || ttl > MaxProviderStickyTTLSeconds {
			return parsed, fmt.Errorf("proxy.sticky_ttl_seconds must be between 0 and %d", MaxProviderStickyTTLSeconds)
		}
		parsed.StickyTTLSeconds = ttl
	}
	return parsed, nil
}

func parseISOCountryList(value any) ([]string, error) {
	var items []string
	switch typed := value.(type) {
	case []string:
		items = typed
	case []any:
		items = make([]string, 0, len(typed))
		for _, entry := range typed {
			str, ok := entry.(string)
			if !ok {
				return nil, fmt.Errorf("proxy.countries entries must be strings")
			}
			items = append(items, str)
		}
	default:
		return nil, fmt.Errorf("proxy.countries must be an array of strings")
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		code := strings.ToUpper(strings.TrimSpace(item))
		if code == "" {
			continue
		}
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
			return nil, fmt.Errorf("invalid proxy country code %q: must be a two-letter ISO code", item)
		}
		if !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out, nil
}

func parseWholeInt(value any, field string) (int, error) {
	switch typed := value.(type) {
	case int:
		return typed, nil
	case int64:
		return int(typed), nil
	case float64:
		if typed != math.Trunc(typed) {
			return 0, fmt.Errorf("%s must be a whole number", field)
		}
		return int(typed), nil
	default:
		return 0, fmt.Errorf("%s must be a number", field)
	}
}

// WithoutProxyPool returns a copy of a provider config map without its proxy
// pool reference: the provider routes direct.
func WithoutProxyPool(providerConfig map[string]any) map[string]any {
	copied := make(map[string]any, len(providerConfig))
	for key, value := range providerConfig {
		if key != "proxy" {
			copied[key] = value
		}
	}
	return copied
}

// ProxyEntry is one proxy endpoint in a custom pool.
type ProxyEntry struct {
	URL     string `json:"url"`
	Country string `json:"country,omitempty"`
}

// CustomProxyPool is a manually created and populated proxy pool.
type CustomProxyPool struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Entries   []ProxyEntry `json:"entries"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// ProxyView is one proxy endpoint exposed to plugins through proxies.query.
type ProxyView struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Country string `json:"country,omitempty"`
	Pool    string `json:"pool"`
	// LatencyMilliseconds is the last measured latency, 0 when unknown.
	LatencyMilliseconds int64 `json:"latency_ms,omitempty"`
}

// ProxyRequire is one proxies.require call.
type ProxyRequire struct {
	// Pool is "" (direct), "auto" (free pool) or a custom pool ID/name.
	Pool string
	// Countries is an OR list of ISO codes; empty accepts any country.
	Countries []string
	// Exclude lists proxy URLs that must not be returned.
	Exclude []string
	// Limit is the maximum number of proxies returned (at least 1).
	Limit int
	// Want is the free-pool country stock to maintain; zero uses the pool default.
	Want int
	// Timeout bounds the wait on the free pool.
	Timeout time.Duration
}

// ProxyRequireResult is the outcome of proxies.require. Proxies is empty for
// a direct pool, a disabled pool, a timeout, or a custom pool without a
// matching entry.
type ProxyRequireResult struct {
	Proxies  []ProxyView
	TimedOut bool
	// Direct reports that the provider is configured without a proxy pool.
	Direct bool
	// Disabled reports that a pool was requested but the router-wide proxy
	// switches are off. The plugin fallback decides: fail, or go direct.
	Disabled bool
}

// RecheckBannedRequest selects banned proxies for manual rechecking.
// Both filters are optional.
type RecheckBannedRequest struct {
	Reason string `json:"reason"`
	Source string `json:"source"`
}

// RecheckBannedResponse reports the number of queued manual rechecks.
type RecheckBannedResponse struct {
	Queued int `json:"queued"`
}

// ─────────────────────────────────────────────
// Agents
// ─────────────────────────────────────────────

// VirtualModel routes requests to its models in list order (fall-through)
// and reports an error only when every model failed.
type VirtualModel struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Models      []VirtualModelEntry `json:"models"`
	// Instruction is prepended to requests as the first user message.
	Instruction string `json:"instruction"`
	// ManagedBy marks provider-maintained virtual models
	// ("provider:<provider-id>:<endpoint-slug>"). Managed models resolve
	// their member list live from the provider list on every call; stored
	// members are ignored. Empty means manually maintained.
	ManagedBy string `json:"managed_by,omitempty"`
	// Disabled takes the virtual model out of routing. Probes still run.
	Disabled bool `json:"disabled,omitempty"`
	// Hidden omits the virtual model from API model listings while keeping it routable.
	Hidden bool `json:"hidden,omitempty"`
	// AutoSort orders the members by the model ranking, best first, on
	// every read. Provider-managed models follow their provider's
	// sort_models switch instead.
	AutoSort  bool      `json:"auto_sort"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProxyDataVersion is the format version of ProxyPoolsBundle and
// DiscoveredProxiesBundle. Both keep the field names of the former combined
// proxy export, so one such file imports into either subsystem.
const ProxyDataVersion = 1

// ProxyPoolsBundle packages the proxy switches, the check cap and the
// manually managed pools for export and import.
type ProxyPoolsBundle struct {
	Version  int               `json:"version"`
	Settings *ProxyDataSetting `json:"settings,omitempty"`
	Pools    []CustomProxyPool `json:"pools"`
}

// DiscoveredProxiesBundle packages the currently healthy discovered proxies
// for export and import. Banned and unchecked proxies are volatile and stay out.
type DiscoveredProxiesBundle struct {
	Version int              `json:"version"`
	Proxies []ProxyDataEntry `json:"proxies"`
}

// ProxyDataSetting carries the proxy switches and the check cap.
type ProxyDataSetting struct {
	Enabled     bool `json:"enabled"`
	PoolEnabled bool `json:"pool_enabled"`
	MaxChecks   int  `json:"max_checks"`
}

// ProxyDataEntry is one discovered proxy. Import queues it for a fresh check.
type ProxyDataEntry struct {
	URL     string `json:"url"`
	Country string `json:"country,omitempty"`
}

// VirtualModelEntry is one fall-through step. List order is the priority.
type VirtualModelEntry struct {
	ModelID ModelId `json:"model_id"`
}

// ─────────────────────────────────────────────
// API Error Responses
// ─────────────────────────────────────────────

// ErrorResponse is the standard error response format for all API endpoints.
type ErrorResponse struct {
	Error string `json:"error" example:"invalid request"`
	// Code names the failure for the UI to branch on; the message is for people. Empty when the UI
	// has no branch for the failure.
	Code string `json:"code,omitempty" example:"already_exists"`
}

// ─────────────────────────────────────────────
// RouterConfiguration
// ─────────────────────────────────────────────

// RouterConfiguration holds deployment-wide instance settings.
type RouterConfiguration struct {
	DisableTelemetry bool `json:"disable_telemetry"`
	// ModelsFilter remembers the dashboard model visibility filter
	// ("all", "enabled", "disabled"). Empty means "all".
	ModelsFilter string `json:"models_filter,omitempty"`
	// ProxyMaxChecks caps parallel proxy checks. Zero keeps the adaptive
	// default. A nil value on write keeps the stored setting.
	ProxyMaxChecks *int `json:"proxy_max_checks,omitempty"`
	// ProxyEnabled switches the whole proxy subsystem. Off keeps all data but
	// stops discovery and sends every provider request direct. A nil value on
	// write keeps the stored setting; the default is on.
	ProxyEnabled *bool `json:"proxy_enabled,omitempty"`
	// ProxyPoolEnabled switches the automatic free pool alone. Off keeps only
	// the manually managed pools. A nil value on write keeps the stored
	// setting; the default is on.
	ProxyPoolEnabled *bool `json:"proxy_pool_enabled,omitempty"`
	// DirectIPv6 lets connections to providers without a proxy use IPv6. A
	// nil value on write keeps the stored setting; the default is IPv4 only.
	DirectIPv6 *bool `json:"direct_ipv6,omitempty"`
	// MaxUploadBytes caps one uploaded or inline attachment in bytes. A nil
	// value on write keeps the stored setting; the default is 32 MiB.
	MaxUploadBytes *int64 `json:"max_upload_bytes,omitempty"`
	// FetchRemoteURLs lets plugins download public http(s) attachment URLs
	// through the router's netguard client. Default is false.
	FetchRemoteURLs *bool `json:"fetch_remote_urls,omitempty"`
	// PluginsAutoUpdate installs compatible repository plugin updates
	// automatically when they do not widen permissions. Default is false.
	PluginsAutoUpdate *bool `json:"plugins_auto_update,omitempty"`
	// TimeZone is the IANA zone of calendar periods, such as
	// "Europe/Berlin". Empty follows the zone of the host. A nil value on
	// write keeps the stored setting.
	TimeZone *string `json:"time_zone,omitempty" example:"Europe/Berlin"`
	// WeekStart is the first day of the week in lower case. A nil value on
	// write keeps the stored setting; the default is "monday".
	WeekStart *string `json:"week_start,omitempty" enums:"monday,tuesday,wednesday,thursday,friday,saturday,sunday"`
	// LogLevel overrides LLM_ROUTER_LOG_LEVEL when non-empty. A nil value on
	// write keeps the stored setting.
	LogLevel *string `json:"log_level,omitempty" enums:",debug,info,warn,error"`
	// EffectiveLogLevel is the active minimum log level of the running
	// server. Read-only: writes and backups ignore it.
	EffectiveLogLevel string `json:"effective_log_level,omitempty" enums:"debug,info,warn,error"`
}

// MaxProxyChecks is the highest accepted RouterConfiguration.ProxyMaxChecks.
const MaxProxyChecks = 2000

// Bounds and default of RouterConfiguration.MaxUploadBytes.
const (
	MinMaxUploadBytes      int64 = 1 << 20
	DefaultMaxUploadBytes  int64 = 32 << 20
	MaxMaxUploadBytes      int64 = 512 << 20
	uploadEnvelopeHeadroom int64 = 4 << 20
)

// MaxJSONBodyBytes derives the JSON body limit from maxUploadBytes, leaving
// room for base64 expansion (4/3) plus envelope fields.
func MaxJSONBodyBytes(maxUploadBytes int64) int64 {
	if maxUploadBytes < MinMaxUploadBytes {
		maxUploadBytes = DefaultMaxUploadBytes
	}
	if maxUploadBytes > MaxMaxUploadBytes {
		maxUploadBytes = MaxMaxUploadBytes
	}
	return (maxUploadBytes*4+2)/3 + uploadEnvelopeHeadroom
}

// MaxMultipartBodyBytes derives the multipart body limit from maxUploadBytes.
func MaxMultipartBodyBytes(maxUploadBytes int64) int64 {
	if maxUploadBytes < MinMaxUploadBytes {
		maxUploadBytes = DefaultMaxUploadBytes
	}
	if maxUploadBytes > MaxMaxUploadBytes {
		maxUploadBytes = MaxMaxUploadBytes
	}
	return maxUploadBytes + uploadEnvelopeHeadroom
}

// Validate checks the configuration ranges.
func (c RouterConfiguration) Validate() error {
	if c.ProxyMaxChecks != nil && (*c.ProxyMaxChecks < 0 || *c.ProxyMaxChecks > MaxProxyChecks) {
		return fmt.Errorf("proxy_max_checks must be between 0 and %d", MaxProxyChecks)
	}
	switch c.ModelsFilter {
	case "", "all", "enabled", "disabled":
	default:
		return fmt.Errorf("models_filter must be one of all, enabled, disabled")
	}
	if c.TimeZone != nil {
		if _, err := calendar.LoadLocation(*c.TimeZone); err != nil {
			return fmt.Errorf("time_zone: %w", err)
		}
	}
	if c.WeekStart != nil {
		if _, err := calendar.ParseWeekday(*c.WeekStart); err != nil {
			return fmt.Errorf("week_start: %w", err)
		}
	}
	if c.LogLevel != nil && *c.LogLevel != "" {
		if _, err := config.ParseLogLevel(*c.LogLevel); err != nil {
			return fmt.Errorf("log_level: %w", err)
		}
	}
	if c.MaxUploadBytes != nil && (*c.MaxUploadBytes < MinMaxUploadBytes || *c.MaxUploadBytes > MaxMaxUploadBytes) {
		return fmt.Errorf("max_upload_bytes must be between %d and %d", MinMaxUploadBytes, MaxMaxUploadBytes)
	}
	return nil
}
