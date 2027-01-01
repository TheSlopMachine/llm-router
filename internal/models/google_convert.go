package models

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ToChat converts a Gemini generateContent request into the router's OpenAI
// chat completion request shape.
func (r *GoogleGenerateContentRequest) ToChat(model ModelId, stream bool) (*ChatCompletionRequest, error) {
	if r == nil {
		return nil, fmt.Errorf("request body is required")
	}
	if strings.TrimSpace(r.CachedContent) != "" {
		return nil, fmt.Errorf("cachedContent is not supported")
	}
	out := &ChatCompletionRequest{
		Model:  model,
		Stream: stream,
	}
	if err := applyGoogleSystemInstruction(out, r.SystemInstruction, r.SystemInstructionSnake); err != nil {
		return nil, err
	}
	if err := applyGoogleContents(out, r.Contents); err != nil {
		return nil, err
	}
	if len(out.Messages) == 0 {
		return nil, fmt.Errorf("contents must not be empty")
	}
	if err := applyGoogleTools(out, r.Tools, r.ToolConfig); err != nil {
		return nil, err
	}
	if err := applyGoogleGenerationConfig(out, r.GenerationConfig); err != nil {
		return nil, err
	}
	if stream {
		out.StreamOptions = &StreamOptions{IncludeUsage: true}
	}
	out.NormalizeAliases()
	return out, nil
}

func applyGoogleSystemInstruction(out *ChatCompletionRequest, primary, fallback *GoogleContent) error {
	instruction := primary
	if instruction == nil {
		instruction = fallback
	}
	if instruction == nil {
		return nil
	}
	var texts []string
	for partIndex, part := range instruction.Parts {
		if part.InlineData != nil || part.FileData != nil || part.FunctionCall != nil || part.FunctionResponse != nil {
			return fmt.Errorf("systemInstruction.parts[%d]: text parts only", partIndex)
		}
		if strings.TrimSpace(part.Text) != "" {
			texts = append(texts, part.Text)
		}
	}
	if len(texts) > 0 {
		out.Messages = append(out.Messages, ChatMessage{
			Role:    "system",
			Content: strings.Join(texts, "\n"),
		})
	}
	return nil
}

func applyGoogleContents(out *ChatCompletionRequest, contents []GoogleContent) error {
	pendingCallIDs := map[string][]string{}
	syntheticCallIndex := 0

	for contentIndex, content := range contents {
		switch content.Role {
		case "model":
			if err := appendGoogleModelMessages(out, contentIndex, content.Parts, pendingCallIDs, &syntheticCallIndex); err != nil {
				return err
			}
		case "", "user", "function":
			if err := appendGoogleUserMessages(out, contentIndex, content.Parts, pendingCallIDs); err != nil {
				return err
			}
		default:
			return fmt.Errorf("contents[%d]: unsupported role %q", contentIndex, content.Role)
		}
	}
	return nil
}

func appendGoogleModelMessages(out *ChatCompletionRequest, contentIndex int, parts []GooglePart, pendingCallIDs map[string][]string, syntheticCallIndex *int) error {
	message := ChatMessage{Role: "assistant"}
	var texts []string

	flushModel := func() {
		if message.ReasoningContent == "" && len(texts) == 0 && len(message.ToolCalls) == 0 {
			return
		}
		message.Content = strings.Join(texts, "\n")
		out.Messages = append(out.Messages, message)
		message = ChatMessage{Role: "assistant"}
		texts = nil
	}

	for partIndex, part := range parts {
		if part.FunctionResponse != nil {
			flushModel()
			toolMessage, err := googleToolMessage(contentIndex, partIndex, part.FunctionResponse, pendingCallIDs)
			if err != nil {
				return err
			}
			out.Messages = append(out.Messages, toolMessage)
			continue
		}
		if part.InlineData != nil || part.FileData != nil {
			return fmt.Errorf("contents[%d].parts[%d]: media parts are not supported in model content", contentIndex, partIndex)
		}
		if part.FunctionCall != nil {
			if part.FunctionCall.Name == "" {
				return fmt.Errorf("contents[%d].parts[%d]: functionCall requires name", contentIndex, partIndex)
			}
			callID := part.FunctionCall.ID
			if callID == "" {
				*syntheticCallIndex++
				callID = fmt.Sprintf("call_%d", *syntheticCallIndex)
				pendingCallIDs[part.FunctionCall.Name] = append(pendingCallIDs[part.FunctionCall.Name], callID)
			}
			arguments := "{}"
			if len(part.FunctionCall.Args) > 0 {
				encoded, err := json.Marshal(part.FunctionCall.Args)
				if err != nil {
					return fmt.Errorf("contents[%d].parts[%d]: functionCall args: %w", contentIndex, partIndex, err)
				}
				arguments = string(encoded)
			}
			toolCall := ChatToolCall{
				ID:   callID,
				Type: "function",
				Function: ChatToolFunction{
					Name:      part.FunctionCall.Name,
					Arguments: arguments,
				},
			}
			if part.ThoughtSignature != "" {
				toolCall.ExtraContent = map[string]any{
					"google": map[string]any{
						"thought_signature": part.ThoughtSignature,
					},
				}
			}
			message.ToolCalls = append(message.ToolCalls, toolCall)
			continue
		}
		if strings.TrimSpace(part.Text) == "" {
			continue
		}
		if part.Thought {
			if message.ReasoningContent != "" {
				message.ReasoningContent += "\n"
			}
			message.ReasoningContent += part.Text
			continue
		}
		texts = append(texts, part.Text)
	}
	flushModel()
	return nil
}

func appendGoogleUserMessages(out *ChatCompletionRequest, contentIndex int, parts []GooglePart, pendingCallIDs map[string][]string) error {
	var messageParts []ChatMessageContentPart
	var texts []string

	flushUser := func() {
		if len(messageParts) == 0 && len(texts) == 0 {
			return
		}
		message := ChatMessage{Role: "user"}
		if len(messageParts) > 0 {
			if len(texts) > 0 {
				messageParts = append(messageParts, ChatMessageContentPart{
					Type: "text",
					Text: strings.Join(texts, "\n"),
				})
			}
			message.ContentParts = messageParts
		} else {
			message.Content = strings.Join(texts, "\n")
		}
		out.Messages = append(out.Messages, message)
		messageParts = nil
		texts = nil
	}

	flushTextsToParts := func() {
		if len(texts) > 0 {
			messageParts = append(messageParts, ChatMessageContentPart{
				Type: "text",
				Text: strings.Join(texts, "\n"),
			})
			texts = nil
		}
	}

	for partIndex, part := range parts {
		switch {
		case part.FunctionCall != nil:
			return fmt.Errorf("contents[%d].parts[%d]: functionCall is not allowed in user content", contentIndex, partIndex)
		case part.FunctionResponse != nil:
			flushUser()
			toolMessage, err := googleToolMessage(contentIndex, partIndex, part.FunctionResponse, pendingCallIDs)
			if err != nil {
				return err
			}
			out.Messages = append(out.Messages, toolMessage)
		case part.InlineData != nil:
			converted, err := googleInlineDataPart(contentIndex, partIndex, part.InlineData)
			if err != nil {
				return err
			}
			flushTextsToParts()
			messageParts = append(messageParts, converted)
		case part.FileData != nil:
			converted, err := googleFileDataPart(contentIndex, partIndex, part.FileData)
			if err != nil {
				return err
			}
			flushTextsToParts()
			messageParts = append(messageParts, converted)
		case strings.TrimSpace(part.Text) != "":
			texts = append(texts, part.Text)
		}
	}
	flushUser()
	return nil
}

func googleToolMessage(contentIndex, partIndex int, functionResponse *GoogleFunctionResponse, pendingCallIDs map[string][]string) (ChatMessage, error) {
	if functionResponse.Name == "" && functionResponse.ID == "" {
		return ChatMessage{}, fmt.Errorf("contents[%d].parts[%d]: functionResponse requires name or id", contentIndex, partIndex)
	}
	callID := functionResponse.ID
	if callID == "" {
		queue := pendingCallIDs[functionResponse.Name]
		if len(queue) > 0 {
			callID = queue[0]
			pendingCallIDs[functionResponse.Name] = queue[1:]
		} else {
			callID = functionResponse.Name
		}
	}
	content := "{}"
	if trimmed := strings.TrimSpace(string(functionResponse.Response)); trimmed != "" && trimmed != "null" {
		content = trimmed
	}
	message := ChatMessage{
		Role:       "tool",
		ToolCallID: callID,
		Name:       functionResponse.Name,
		Content:    content,
	}
	if len(functionResponse.Parts) > 0 {
		messageParts := make([]ChatMessageContentPart, 0, len(functionResponse.Parts)+1)
		messageParts = append(messageParts, ChatMessageContentPart{Type: "text", Text: content})
		for _, responsePart := range functionResponse.Parts {
			switch {
			case responsePart.InlineData != nil:
				converted, err := googleInlineDataPart(contentIndex, partIndex, responsePart.InlineData)
				if err != nil {
					return ChatMessage{}, err
				}
				messageParts = append(messageParts, converted)
			case responsePart.FileData != nil:
				converted, err := googleFileDataPart(contentIndex, partIndex, responsePart.FileData)
				if err != nil {
					return ChatMessage{}, err
				}
				messageParts = append(messageParts, converted)
			}
		}
		if len(messageParts) > 1 {
			message.ContentParts = messageParts
		}
	}
	return message, nil
}

func googleInlineDataPart(contentIndex, partIndex int, blob *GoogleBlob) (ChatMessageContentPart, error) {
	if blob.MimeType == "" || blob.Data == "" {
		return ChatMessageContentPart{}, fmt.Errorf("contents[%d].parts[%d]: inlineData requires mimeType and data", contentIndex, partIndex)
	}
	mimeType := strings.ToLower(strings.TrimSpace(blob.MimeType))
	if strings.HasPrefix(mimeType, "image/") {
		return ChatMessageContentPart{
			Type:     "image_url",
			ImageURL: &ChatMessageImageURL{URL: "data:" + blob.MimeType + ";base64," + blob.Data},
		}, nil
	}
	if strings.HasPrefix(mimeType, "video/") {
		return ChatMessageContentPart{
			Type:     "video_url",
			VideoURL: &ChatMessageVideoURL{URL: "data:" + blob.MimeType + ";base64," + blob.Data},
		}, nil
	}
	if audioFormat, ok := googleAudioFormat(mimeType); ok {
		return ChatMessageContentPart{
			Type:       "input_audio",
			InputAudio: &ChatMessageInputAudio{Data: blob.Data, Format: audioFormat},
		}, nil
	}
	file, err := newChatMessageFile("data:"+blob.MimeType+";base64,"+blob.Data, "", "")
	if err != nil {
		return ChatMessageContentPart{}, fmt.Errorf("contents[%d].parts[%d]: %w", contentIndex, partIndex, err)
	}
	return ChatMessageContentPart{Type: "file", File: file}, nil
}

func googleAudioFormat(mimeType string) (string, bool) {
	switch mimeType {
	case "audio/wav", "audio/x-wav":
		return "wav", true
	case "audio/mpeg", "audio/mp3":
		return "mp3", true
	case "audio/aiff", "audio/x-aiff":
		return "aiff", true
	case "audio/aac":
		return "aac", true
	case "audio/ogg", "audio/opus":
		return "ogg", true
	case "audio/flac", "audio/x-flac":
		return "flac", true
	case "audio/m4a", "audio/x-m4a", "audio/mp4":
		return "m4a", true
	case "audio/webm":
		return "webm", true
	case "audio/pcm", "audio/l16":
		return "pcm16", true
	default:
		return "", false
	}
}

func googleFileDataPart(contentIndex, partIndex int, fileData *GoogleFileData) (ChatMessageContentPart, error) {
	fileURI := strings.TrimSpace(fileData.FileURI)
	if fileURI == "" {
		return ChatMessageContentPart{}, fmt.Errorf("contents[%d].parts[%d]: fileData requires fileUri", contentIndex, partIndex)
	}
	mimeType := strings.ToLower(strings.TrimSpace(fileData.MimeType))
	isHTTP := strings.HasPrefix(fileURI, "https://") || strings.HasPrefix(fileURI, "http://")
	if isHTTP && strings.HasPrefix(mimeType, "video/") {
		return ChatMessageContentPart{
			Type:     "video_url",
			VideoURL: &ChatMessageVideoURL{URL: fileURI},
		}, nil
	}
	if isHTTP && (mimeType == "" || strings.HasPrefix(mimeType, "image/")) {
		return ChatMessageContentPart{
			Type:     "image_url",
			ImageURL: &ChatMessageImageURL{URL: fileURI},
		}, nil
	}
	return ChatMessageContentPart{}, fmt.Errorf("contents[%d].parts[%d]: %w: fileUri %q is not supported", contentIndex, partIndex, ErrInvalidAttachment, fileURI)
}

func applyGoogleTools(out *ChatCompletionRequest, tools []GoogleTool, toolConfig *GoogleToolConfig) error {
	for toolIndex, tool := range tools {
		if err := rejectUnsupportedGoogleTool(toolIndex, tool); err != nil {
			return err
		}
		for declarationIndex, declaration := range tool.FunctionDeclarations {
			if declaration.Name == "" {
				return fmt.Errorf("tools[%d].functionDeclarations[%d]: name is required", toolIndex, declarationIndex)
			}
			parameters := declaration.ParametersJsonSchema
			if len(parameters) == 0 && len(declaration.Parameters) > 0 {
				parameters = normalizeGoogleSchemaMap(declaration.Parameters)
			}
			out.Tools = append(out.Tools, ChatTool{
				Type: "function",
				Function: &ChatToolFunction{
					Name:        declaration.Name,
					Description: declaration.Description,
					Parameters:  parameters,
				},
			})
		}
	}
	if toolConfig == nil || toolConfig.FunctionCallingConfig == nil {
		return nil
	}
	callingConfig := toolConfig.FunctionCallingConfig
	switch strings.ToUpper(strings.TrimSpace(callingConfig.Mode)) {
	case "", "AUTO":
		out.ToolChoice = "auto"
	case "NONE":
		out.ToolChoice = "none"
	case "ANY":
		if len(callingConfig.AllowedFunctionNames) == 1 {
			out.ToolChoice = map[string]any{
				"type":     "function",
				"function": map[string]any{"name": callingConfig.AllowedFunctionNames[0]},
			}
		} else {
			out.ToolChoice = "required"
		}
	case "VALIDATED":
		out.ToolChoice = "auto"
	default:
		return fmt.Errorf("toolConfig.functionCallingConfig.mode: unsupported mode %q", callingConfig.Mode)
	}
	return nil
}

func rejectUnsupportedGoogleTool(toolIndex int, tool GoogleTool) error {
	checks := []struct {
		name string
		raw  json.RawMessage
	}{
		{"googleSearch", tool.GoogleSearch},
		{"googleSearchRetrieval", tool.GoogleSearchRetrieval},
		{"codeExecution", tool.CodeExecution},
		{"urlContext", tool.URLContext},
	}
	for _, check := range checks {
		trimmed := strings.TrimSpace(string(check.raw))
		if trimmed != "" && trimmed != "null" {
			return fmt.Errorf("tools[%d]: %s is not supported", toolIndex, check.name)
		}
	}
	return nil
}

func applyGoogleGenerationConfig(out *ChatCompletionRequest, generationConfig *GoogleGenerationConfig) error {
	if generationConfig == nil {
		return nil
	}
	if generationConfig.MaxOutputTokens > 0 {
		out.MaxTokens = &generationConfig.MaxOutputTokens
	}
	out.Temperature = generationConfig.Temperature
	out.TopP = generationConfig.TopP
	if len(generationConfig.StopSequences) > 0 {
		out.Stop = generationConfig.StopSequences
	}
	if generationConfig.CandidateCount != nil && *generationConfig.CandidateCount > 0 {
		out.N = generationConfig.CandidateCount
	}
	if generationConfig.Seed != nil {
		out.Seed = generationConfig.Seed
	}
	if generationConfig.PresencePenalty != nil {
		out.PresencePenalty = generationConfig.PresencePenalty
	}
	if generationConfig.FrequencyPenalty != nil {
		out.FrequencyPenalty = generationConfig.FrequencyPenalty
	}
	switch strings.ToLower(strings.TrimSpace(generationConfig.ResponseMimeType)) {
	case "", "text/plain":
	case "application/json":
		schema := generationConfig.ResponseJsonSchema
		if len(schema) == 0 && len(generationConfig.ResponseSchema) > 0 {
			schema = normalizeGoogleSchemaMap(generationConfig.ResponseSchema)
		}
		if len(schema) > 0 {
			out.ResponseFormat = map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   "response",
					"schema": schema,
				},
			}
		} else {
			out.ResponseFormat = map[string]any{"type": "json_object"}
		}
	default:
		return fmt.Errorf("generationConfig.responseMimeType: unsupported mime type %q", generationConfig.ResponseMimeType)
	}
	if generationConfig.ThinkingConfig != nil {
		if level := strings.ToLower(strings.TrimSpace(generationConfig.ThinkingConfig.ThinkingLevel)); level != "" {
			out.ReasoningEffort = &level
		}
	}
	return nil
}

func normalizeGoogleSchemaMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	output := make(map[string]any, len(input))
	for key, value := range input {
		if key == "type" {
			if typeName, ok := value.(string); ok {
				output[key] = normalizeGoogleSchemaType(typeName)
				continue
			}
		}
		output[key] = normalizeGoogleSchemaValue(value)
	}
	return output
}

func normalizeGoogleSchemaValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return normalizeGoogleSchemaMap(typed)
	case []any:
		items := make([]any, len(typed))
		for index, item := range typed {
			items[index] = normalizeGoogleSchemaValue(item)
		}
		return items
	default:
		return value
	}
}

func normalizeGoogleSchemaType(typeName string) string {
	switch typeName {
	case "OBJECT", "STRING", "INTEGER", "NUMBER", "BOOLEAN", "ARRAY", "NULL":
		return strings.ToLower(typeName)
	default:
		return typeName
	}
}

// GoogleFinishReason maps OpenAI finish reasons to Gemini FinishReason enums.
func GoogleFinishReason(reason string) string {
	switch reason {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	case "stop", "tool_calls", "":
		return "STOP"
	default:
		return "STOP"
	}
}

// ExtractGoogleThoughtSignature retrieves a preserved Gemini thought signature
// from ChatToolCall.ExtraContent when present.
func ExtractGoogleThoughtSignature(extraContent map[string]any) string {
	if len(extraContent) == 0 {
		return ""
	}
	googleMap, ok := extraContent["google"].(map[string]any)
	if !ok {
		return ""
	}
	signature, _ := googleMap["thought_signature"].(string)
	return signature
}

// GoogleGenerateContentResponseFromChat converts an OpenAI chat completion
// response into the Gemini generateContent wire shape.
func GoogleGenerateContentResponseFromChat(response *ChatCompletionResponse, model string) *GoogleGenerateContentResponse {
	if model == "" && response != nil {
		model = response.Model
	}
	output := &GoogleGenerateContentResponse{
		Candidates:   make([]GoogleCandidate, 0),
		ModelVersion: model,
	}
	if response == nil {
		return output
	}
	output.ResponseID = response.ID
	output.UsageMetadata = GoogleUsageMetadataFromChat(&response.Usage)
	for _, choice := range response.Choices {
		parts := make([]GooglePart, 0)
		if strings.TrimSpace(choice.Message.ReasoningContent) != "" {
			parts = append(parts, GooglePart{
				Thought: true,
				Text:    choice.Message.ReasoningContent,
			})
		}
		if strings.TrimSpace(choice.Message.Content) != "" {
			parts = append(parts, GooglePart{Text: choice.Message.Content})
		}
		for _, toolCall := range choice.Message.ToolCalls {
			args := map[string]any{}
			if trimmed := strings.TrimSpace(toolCall.Function.Arguments); trimmed != "" {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && parsed != nil {
					args = parsed
				}
			}
			parts = append(parts, GooglePart{
				ThoughtSignature: ExtractGoogleThoughtSignature(toolCall.ExtraContent),
				FunctionCall: &GoogleFunctionCall{
					ID:   toolCall.ID,
					Name: toolCall.Function.Name,
					Args: args,
				},
			})
		}
		output.Candidates = append(output.Candidates, GoogleCandidate{
			Content: GoogleContent{
				Role:  "model",
				Parts: parts,
			},
			FinishReason: GoogleFinishReason(choice.FinishReason),
			Index:        choice.Index,
		})
	}
	return output
}

// GoogleUsageMetadataFromChat maps OpenAI token usage onto Gemini UsageMetadata.
func GoogleUsageMetadataFromChat(usage *ChatCompletionUsage) *GoogleUsageMetadata {
	if usage == nil {
		return nil
	}
	metadata := &GoogleUsageMetadata{
		PromptTokenCount:     usage.PromptTokens,
		CandidatesTokenCount: usage.CompletionTokens,
		TotalTokenCount:      usage.TotalTokens,
	}
	if usage.CompletionTokensDetails != nil {
		metadata.ThoughtsTokenCount = usage.CompletionTokensDetails.ReasoningTokens
		var details []GoogleModalityTokenCount
		if textTokens := usage.CompletionTokens - usage.CompletionTokensDetails.AudioTokens - usage.CompletionTokensDetails.ImageTokens - usage.CompletionTokensDetails.ReasoningTokens; textTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "TEXT", TokenCount: textTokens})
		}
		if usage.CompletionTokensDetails.AudioTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "AUDIO", TokenCount: usage.CompletionTokensDetails.AudioTokens})
		}
		if usage.CompletionTokensDetails.ImageTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "IMAGE", TokenCount: usage.CompletionTokensDetails.ImageTokens})
		}
		metadata.CandidatesTokensDetails = details
	}
	if usage.PromptTokensDetails != nil {
		metadata.CachedContentTokenCount = usage.PromptTokensDetails.CachedTokens
		var details []GoogleModalityTokenCount
		mediaTotal := usage.PromptTokensDetails.ImageTokens + usage.PromptTokensDetails.AudioTokens + usage.PromptTokensDetails.VideoTokens + usage.PromptTokensDetails.FileTokens
		if mediaTotal > 0 {
			if textTokens := usage.PromptTokens - mediaTotal; textTokens > 0 {
				details = append(details, GoogleModalityTokenCount{Modality: "TEXT", TokenCount: textTokens})
			}
		}
		if usage.PromptTokensDetails.ImageTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "IMAGE", TokenCount: usage.PromptTokensDetails.ImageTokens})
		}
		if usage.PromptTokensDetails.AudioTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "AUDIO", TokenCount: usage.PromptTokensDetails.AudioTokens})
		}
		if usage.PromptTokensDetails.VideoTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "VIDEO", TokenCount: usage.PromptTokensDetails.VideoTokens})
		}
		if usage.PromptTokensDetails.FileTokens > 0 {
			details = append(details, GoogleModalityTokenCount{Modality: "DOCUMENT", TokenCount: usage.PromptTokensDetails.FileTokens})
		}
		metadata.PromptTokensDetails = details
	}
	return metadata
}
