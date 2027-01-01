package models

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestInputModalitiesVideoAndFileMIME(t *testing.T) {
	req := &ChatCompletionRequest{
		Messages: []ChatMessage{{
			Role: "user",
			ContentParts: []ChatMessageContentPart{
				{Type: "video_url", VideoURL: &ChatMessageVideoURL{URL: "https://example.com/a.mp4"}},
				{Type: "file", File: &ChatMessageFile{FileData: "data:audio/mpeg;base64,AAAA", Filename: "a.mp3"}},
				{Type: "file", File: &ChatMessageFile{FileData: "data:image/png;base64,AAAA", Filename: "a.png"}},
				{Type: "file", File: &ChatMessageFile{FileData: "data:application/pdf;base64,AAAA", Filename: "a.pdf"}},
			},
		}},
	}
	got := req.InputModalities()
	want := []string{"image", "audio", "video", "file"}
	if !slices.Equal(got, want) {
		t.Fatalf("InputModalities() = %v, want %v", got, want)
	}
}

func TestResponsesMediaAndUsageDetails(t *testing.T) {
	req := &ResponseRequest{
		Model: "p/m",
		Input: json.RawMessage(`[{"type":"message","role":"user","content":[
			{"type":"input_text","text":"watch and listen"},
			{"type":"input_video","video_url":"https://example.com/clip.mp4"},
			{"type":"input_audio","input_audio":{"data":"AAAA","format":"mp3"}}
		]}]`),
	}
	chat, err := req.ToChat()
	if err != nil {
		t.Fatalf("ToChat: %v", err)
	}
	parts := chat.Messages[0].ContentParts
	if len(parts) != 3 || parts[1].VideoURL == nil || parts[2].InputAudio == nil {
		t.Fatalf("unexpected converted parts: %+v", parts)
	}
	obj := ResponseObjectFromChat("resp_1", req, &ChatCompletionResponse{
		Model:   "p/m",
		Choices: []ChatCompletionChoice{{Message: ChatMessage{Role: "assistant", Content: "ok"}}},
		Usage: ChatCompletionUsage{
			PromptTokens:            100,
			CompletionTokens:        20,
			TotalTokens:             120,
			PromptTokensDetails:     &PromptTokensDetails{ImageTokens: 30, VideoTokens: 40, AudioTokens: 10},
			CompletionTokensDetails: &CompletionTokensDetails{ReasoningTokens: 5, ImageTokens: 2},
		},
	})
	if obj.Usage == nil || obj.Usage.InputTokensDetails == nil || obj.Usage.InputTokensDetails.VideoTokens != 40 {
		t.Fatalf("missing input token details: %+v", obj.Usage)
	}
	if obj.Usage.OutputTokensDetails == nil || obj.Usage.OutputTokensDetails.ImageTokens != 2 {
		t.Fatalf("missing output token details: %+v", obj.Usage)
	}
	unknown := &ResponseRequest{
		Model: "p/m",
		Input: json.RawMessage(`[{"type":"message","role":"user","content":[{"type":"mystery_block"}]}]`),
	}
	if _, err := unknown.ToChat(); err == nil {
		t.Fatal("expected unknown non-text block to fail closed")
	}
}

func TestGoogleMediaAndUsageDetails(t *testing.T) {
	req := &GoogleGenerateContentRequest{
		Contents: []GoogleContent{{
			Role: "user",
			Parts: []GooglePart{
				{InlineData: &GoogleBlob{MimeType: "video/mp4", Data: "AAAA"}},
				{InlineData: &GoogleBlob{MimeType: "audio/ogg", Data: "BBBB"}},
				{FileData: &GoogleFileData{MimeType: "video/webm", FileURI: "https://example.com/v.webm"}},
			},
		}},
	}
	chat, err := req.ToChat("p/m", false)
	if err != nil {
		t.Fatalf("ToChat: %v", err)
	}
	parts := chat.Messages[0].ContentParts
	if len(parts) != 3 || parts[0].VideoURL == nil || parts[1].InputAudio == nil || parts[1].InputAudio.Format != "ogg" || parts[2].VideoURL == nil {
		t.Fatalf("unexpected parts: %+v", parts)
	}
	meta := GoogleUsageMetadataFromChat(&ChatCompletionUsage{
		PromptTokens:            100,
		CompletionTokens:        30,
		TotalTokens:             130,
		PromptTokensDetails:     &PromptTokensDetails{ImageTokens: 20, VideoTokens: 30, AudioTokens: 10, FileTokens: 5, CachedTokens: 8},
		CompletionTokensDetails: &CompletionTokensDetails{ReasoningTokens: 10, ImageTokens: 4},
	})
	if len(meta.PromptTokensDetails) != 5 || len(meta.CandidatesTokensDetails) != 2 {
		t.Fatalf("unexpected google modality details: prompt=%+v cand=%+v", meta.PromptTokensDetails, meta.CandidatesTokensDetails)
	}
}

func TestAnthropicDocumentContentSourceAndCacheUsage(t *testing.T) {
	req := &AnthropicMessageRequest{
		Model: "p/m",
		Messages: []json.RawMessage{
			json.RawMessage(`{"role":"user","content":[{"type":"document","title":"Spec","context":"Ref","source":{"type":"content","content":[{"type":"text","text":"hello"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}}]}`),
		},
	}
	chat, err := req.ToChat()
	if err != nil {
		t.Fatalf("ToChat: %v", err)
	}
	parts := chat.Messages[0].ContentParts
	if len(parts) != 3 || parts[0].Text != "Spec\nRef" || parts[1].Text != "hello" || parts[2].ImageURL == nil {
		t.Fatalf("unexpected expanded document parts: %+v", parts)
	}
	out := AnthropicMessageFromChat(&ChatCompletionResponse{
		ID:    "msg_1",
		Model: "p/m",
		Usage: ChatCompletionUsage{
			PromptTokens:        50,
			CompletionTokens:    10,
			PromptTokensDetails: &PromptTokensDetails{CachedTokens: 12, CacheWriteTokens: 7},
		},
	}, "p/m")
	if out.Usage.CacheReadInputTokens != 12 || out.Usage.CacheCreationInputTokens != 7 {
		t.Fatalf("unexpected anthropic cache usage: %+v", out.Usage)
	}
}
