package models

import "encoding/json"

// GoogleGenerateContentRequest is the Gemini generateContent /
// streamGenerateContent / countTokens request body.
type GoogleGenerateContentRequest struct {
	Model                  string                  `json:"model,omitempty"`
	Contents               []GoogleContent         `json:"contents"`
	SystemInstruction      *GoogleContent          `json:"systemInstruction,omitempty"`
	SystemInstructionSnake *GoogleContent          `json:"system_instruction,omitempty"`
	Tools                  []GoogleTool            `json:"tools,omitempty"`
	ToolConfig             *GoogleToolConfig       `json:"toolConfig,omitempty"`
	GenerationConfig       *GoogleGenerationConfig `json:"generationConfig,omitempty"`
	SafetySettings         []json.RawMessage       `json:"safetySettings,omitempty"`
	CachedContent          string                  `json:"cachedContent,omitempty"`
	Labels                 map[string]string       `json:"labels,omitempty"`
}

// GoogleContent is one turn in a Gemini conversation.
type GoogleContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []GooglePart `json:"parts"`
}

// GooglePart is one content part inside a Gemini Content message.
type GooglePart struct {
	Text             string                  `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	InlineData       *GoogleBlob             `json:"inlineData,omitempty"`
	FileData         *GoogleFileData         `json:"fileData,omitempty"`
	FunctionCall     *GoogleFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *GoogleFunctionResponse `json:"functionResponse,omitempty"`
}

// GoogleBlob carries inline base64-encoded media bytes.
type GoogleBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// GoogleFileData references an external media URI.
type GoogleFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

// GoogleFunctionCall represents a model-issued tool invocation.
type GoogleFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

// GoogleFunctionResponsePart carries multimodal media inside a Gemini functionResponse.
type GoogleFunctionResponsePart struct {
	InlineData *GoogleBlob     `json:"inlineData,omitempty"`
	FileData   *GoogleFileData `json:"fileData,omitempty"`
}

// GoogleFunctionResponse carries the result of a tool invocation.
type GoogleFunctionResponse struct {
	ID       string                       `json:"id,omitempty"`
	Name     string                       `json:"name"`
	Response json.RawMessage              `json:"response"`
	Parts    []GoogleFunctionResponsePart `json:"parts,omitempty"`
}

// GoogleTool declares tools made available to the model.
type GoogleTool struct {
	FunctionDeclarations  []GoogleFunctionDeclaration `json:"functionDeclarations,omitempty"`
	GoogleSearch          json.RawMessage             `json:"googleSearch,omitempty"`
	GoogleSearchRetrieval json.RawMessage             `json:"googleSearchRetrieval,omitempty"`
	CodeExecution         json.RawMessage             `json:"codeExecution,omitempty"`
	URLContext            json.RawMessage             `json:"urlContext,omitempty"`
}

// GoogleFunctionDeclaration describes one callable function tool.
type GoogleFunctionDeclaration struct {
	Name                 string         `json:"name"`
	Description          string         `json:"description,omitempty"`
	Parameters           map[string]any `json:"parameters,omitempty"`
	ParametersJsonSchema map[string]any `json:"parametersJsonSchema,omitempty"`
}

// GoogleToolConfig controls how the model selects tools.
type GoogleToolConfig struct {
	FunctionCallingConfig *GoogleFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

// GoogleFunctionCallingConfig configures Gemini function calling mode.
type GoogleFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

// GoogleGenerationConfig configures sampling, output format, and thinking.
type GoogleGenerationConfig struct {
	MaxOutputTokens    int                   `json:"maxOutputTokens,omitempty"`
	Temperature        *float64              `json:"temperature,omitempty"`
	TopP               *float64              `json:"topP,omitempty"`
	TopK               *int                  `json:"topK,omitempty"`
	StopSequences      []string              `json:"stopSequences,omitempty"`
	CandidateCount     *int                  `json:"candidateCount,omitempty"`
	Seed               *int64                `json:"seed,omitempty"`
	PresencePenalty    *float64              `json:"presencePenalty,omitempty"`
	FrequencyPenalty   *float64              `json:"frequencyPenalty,omitempty"`
	ResponseMimeType   string                `json:"responseMimeType,omitempty"`
	ResponseSchema     map[string]any        `json:"responseSchema,omitempty"`
	ResponseJsonSchema map[string]any        `json:"responseJsonSchema,omitempty"`
	ThinkingConfig     *GoogleThinkingConfig `json:"thinkingConfig,omitempty"`
}

// GoogleThinkingConfig controls Gemini reasoning output and budgets.
type GoogleThinkingConfig struct {
	IncludeThoughts *bool  `json:"includeThoughts,omitempty"`
	ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}

// GoogleGenerateContentResponse is the Gemini generateContent response body.
type GoogleGenerateContentResponse struct {
	Candidates    []GoogleCandidate    `json:"candidates"`
	UsageMetadata *GoogleUsageMetadata `json:"usageMetadata,omitempty"`
	ModelVersion  string               `json:"modelVersion,omitempty"`
	ResponseID    string               `json:"responseId,omitempty"`
}

// GoogleCandidate is one generated completion candidate.
type GoogleCandidate struct {
	Content      GoogleContent `json:"content"`
	FinishReason string        `json:"finishReason,omitempty"`
	Index        int           `json:"index"`
}

// GoogleModalityTokenCount breaks down token usage by modality.
type GoogleModalityTokenCount struct {
	Modality   string `json:"modality"`
	TokenCount int    `json:"tokenCount"`
}

// GoogleUsageMetadata carries token counts for a Gemini response.
type GoogleUsageMetadata struct {
	PromptTokenCount        int                        `json:"promptTokenCount"`
	CandidatesTokenCount    int                        `json:"candidatesTokenCount,omitempty"`
	TotalTokenCount         int                        `json:"totalTokenCount"`
	ThoughtsTokenCount      int                        `json:"thoughtsTokenCount,omitempty"`
	CachedContentTokenCount int                        `json:"cachedContentTokenCount,omitempty"`
	PromptTokensDetails     []GoogleModalityTokenCount `json:"promptTokensDetails,omitempty"`
	CandidatesTokensDetails []GoogleModalityTokenCount `json:"candidatesTokensDetails,omitempty"`
}

// GoogleCountTokensRequest accepts either direct contents or a wrapped
// generateContentRequest field.
type GoogleCountTokensRequest struct {
	Contents               []GoogleContent               `json:"contents"`
	SystemInstruction      *GoogleContent                `json:"systemInstruction,omitempty"`
	SystemInstructionSnake *GoogleContent                `json:"system_instruction,omitempty"`
	Tools                  []GoogleTool                  `json:"tools,omitempty"`
	ToolConfig             *GoogleToolConfig             `json:"toolConfig,omitempty"`
	GenerationConfig       *GoogleGenerationConfig       `json:"generationConfig,omitempty"`
	GenerateContentRequest *GoogleGenerateContentRequest `json:"generateContentRequest,omitempty"`
}

// EffectiveRequest returns the underlying GenerateContentRequest for counting.
func (r *GoogleCountTokensRequest) EffectiveRequest() *GoogleGenerateContentRequest {
	if r.GenerateContentRequest != nil {
		return r.GenerateContentRequest
	}
	return &GoogleGenerateContentRequest{
		Contents:               r.Contents,
		SystemInstruction:      r.SystemInstruction,
		SystemInstructionSnake: r.SystemInstructionSnake,
		Tools:                  r.Tools,
		ToolConfig:             r.ToolConfig,
		GenerationConfig:       r.GenerationConfig,
	}
}

// GoogleCountTokensResponse is the Gemini countTokens response body.
type GoogleCountTokensResponse struct {
	TotalTokens int `json:"totalTokens"`
}

// GoogleEmbedContentRequest is the Gemini embedContent request body.
type GoogleEmbedContentRequest struct {
	Model                string        `json:"model,omitempty"`
	Content              GoogleContent `json:"content"`
	TaskType             string        `json:"taskType,omitempty"`
	Title                string        `json:"title,omitempty"`
	OutputDimensionality int           `json:"outputDimensionality,omitempty"`
}

// GoogleBatchEmbedContentsRequest is the Gemini batchEmbedContents request body.
type GoogleBatchEmbedContentsRequest struct {
	Requests []GoogleEmbedContentRequest `json:"requests"`
}

// GoogleContentEmbedding holds one embedding vector in Gemini shape.
type GoogleContentEmbedding struct {
	Values []float64 `json:"values"`
}

// GoogleEmbedContentResponse is the Gemini embedContent response body.
type GoogleEmbedContentResponse struct {
	Embedding GoogleContentEmbedding `json:"embedding"`
}

// GoogleBatchEmbedContentsResponse is the Gemini batchEmbedContents response body.
type GoogleBatchEmbedContentsResponse struct {
	Embeddings []GoogleContentEmbedding `json:"embeddings"`
}

// GoogleModelEntry is one model card in the Gemini /v1beta/models shape.
type GoogleModelEntry struct {
	Name                       string   `json:"name"`
	Version                    string   `json:"version,omitempty"`
	DisplayName                string   `json:"displayName,omitempty"`
	Description                string   `json:"description,omitempty"`
	InputTokenLimit            int64    `json:"inputTokenLimit,omitempty"`
	OutputTokenLimit           int64    `json:"outputTokenLimit,omitempty"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods,omitempty"`
}

// GoogleModelListResponse is the GET /v1beta/models response body.
type GoogleModelListResponse struct {
	Models []GoogleModelEntry `json:"models"`
}

// GoogleInternalRequest wraps a generateContent request for /v1internal:*.
type GoogleInternalRequest struct {
	Project   string                        `json:"project,omitempty"`
	Model     string                        `json:"model"`
	UserAgent string                        `json:"userAgent,omitempty"`
	RequestID string                        `json:"requestId,omitempty"`
	Request   *GoogleGenerateContentRequest `json:"request"`
}

// GoogleInternalResponse wraps a generateContent response for /v1internal:*.
type GoogleInternalResponse struct {
	Response *GoogleGenerateContentResponse `json:"response"`
	TraceID  string                         `json:"traceId,omitempty"`
}

// GoogleInternalCountTokensRequest wraps a countTokens request for /v1internal:countTokens.
type GoogleInternalCountTokensRequest struct {
	Model   string                        `json:"model,omitempty"`
	Request *GoogleGenerateContentRequest `json:"request"`
}

// GoogleInternalLoadCodeAssistResponse is the minimal descriptor returned by /v1internal:loadCodeAssist.
type GoogleInternalLoadCodeAssistResponse struct {
	CloudAICompanionProject string                  `json:"cloudaicompanionProject"`
	CurrentTier             *GoogleInternalUserTier `json:"currentTier,omitempty"`
}

// GoogleInternalUserTier describes the tier in /v1internal:loadCodeAssist.
type GoogleInternalUserTier struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GoogleInternalAvailableModel describes one entry in /v1internal:fetchAvailableModels.
type GoogleInternalAvailableModel struct {
	DisplayName string `json:"displayName,omitempty"`
	MaxTokens   int64  `json:"maxTokens,omitempty"`
}

// GoogleInternalAvailableModelsResponse is the /v1internal:fetchAvailableModels response body.
type GoogleInternalAvailableModelsResponse struct {
	Models map[string]GoogleInternalAvailableModel `json:"models"`
}
