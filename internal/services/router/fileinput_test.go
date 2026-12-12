package router

import (
	"context"
	"errors"
	"io"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func fileRequest(model string) *models.ChatCompletionRequest {
	return &models.ChatCompletionRequest{
		Model: models.ModelId(model),
		Messages: []models.ChatMessage{{Role: "user", ContentParts: []models.ChatMessageContentPart{
			{Type: "text", Text: "summarize"},
			{Type: "file", File: &models.ChatMessageFile{FileData: "data:application/pdf;base64,JVBE", Filename: "a.pdf"}},
		}}},
	}
}

func imageChatRequest(model string) *models.ChatCompletionRequest {
	return &models.ChatCompletionRequest{
		Model: models.ModelId(model),
		Messages: []models.ChatMessage{{Role: "user", ContentParts: []models.ChatMessageContentPart{
			{Type: "text", Text: "describe"},
			{Type: "image_url", ImageURL: &models.ChatMessageImageURL{URL: "data:image/png;base64,iVBO"}},
		}}},
	}
}

func TestRouterService_InputModalityGate(t *testing.T) {
	service, credentialService, modelInfoService, mock := setupSpeechRouter(t)
	addTranscribeCred(t, credentialService, "Cred 1")
	mock.infos = []models.ModelInfo{
		{Name: "text-only", InputModalities: []string{"text", "image"}},
		{Name: "doc-model", InputModalities: []string{"text", "file"}},
		{Name: "undeclared"},
	}
	ctx0 := context.Background()
	if _, err := modelInfoService.GetModelInfos(ctx0, "mock"); err != nil {
		t.Fatalf("warm model cache: %v", err)
	}
	if _, err := service.Complete(ctx0, imageChatRequest("mock/doc-model"), nil); !errors.Is(err, apierrors.ErrInputNotSupported) {
		t.Fatalf("image to doc-only model: got %v, want ErrInputNotSupported", err)
	}
	if _, err := service.Complete(ctx0, imageChatRequest("mock/text-only"), nil); err != nil {
		t.Fatalf("image to image model: %v", err)
	}
	if _, err := service.Complete(ctx0, imageChatRequest("mock/undeclared"), nil); err != nil {
		t.Fatalf("image to undeclared model: %v", err)
	}
	ctx := context.Background()
	if _, err := modelInfoService.GetModelInfos(ctx, "mock"); err != nil {
		t.Fatalf("warm model cache: %v", err)
	}

	if _, err := service.Complete(ctx, fileRequest("mock/text-only"), nil); !errors.Is(err, apierrors.ErrInputNotSupported) {
		t.Fatalf("text-only model: got %v, want ErrInputNotSupported", err)
	}
	if err := service.CompleteStream(ctx, fileRequest("mock/text-only"), io.Discard, nil); !errors.Is(err, apierrors.ErrInputNotSupported) {
		t.Fatalf("text-only stream: got %v, want ErrInputNotSupported", err)
	}
	if _, err := service.Complete(ctx, fileRequest("mock/doc-model"), nil); err != nil {
		t.Fatalf("doc model: %v", err)
	}
	if _, err := service.Complete(ctx, fileRequest("mock/undeclared"), nil); err != nil {
		t.Fatalf("model without declared modalities: %v", err)
	}
	plain := &models.ChatCompletionRequest{Model: "mock/text-only", Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}}
	if _, err := service.Complete(ctx, plain, nil); err != nil {
		t.Fatalf("text request on text-only model: %v", err)
	}
}

func TestRouterService_ChatLimitGate(t *testing.T) {
	service, credentialService, modelInfoService, mock := setupSpeechRouter(t)
	addTranscribeCred(t, credentialService, "Cred 1")
	noStreaming := false
	mock.infos = []models.ModelInfo{
		{Name: "classifier", Streaming: &noStreaming, MaxMessages: 1},
		{Name: "undeclared"},
	}
	ctx := context.Background()
	if _, err := modelInfoService.GetModelInfos(ctx, "mock"); err != nil {
		t.Fatalf("warm model cache: %v", err)
	}
	request := func(model string, messages ...string) *models.ChatCompletionRequest {
		chat := &models.ChatCompletionRequest{Model: models.ModelId(model)}
		for _, content := range messages {
			chat.Messages = append(chat.Messages, models.ChatMessage{Role: "user", Content: content})
		}
		return chat
	}

	if err := service.CompleteStream(ctx, request("mock/classifier", "hi"), io.Discard, nil); !errors.Is(err, apierrors.ErrEndpointNotSupported) {
		t.Fatalf("stream to non-streaming model: got %v, want ErrEndpointNotSupported", err)
	}
	if _, err := service.Complete(ctx, request("mock/classifier", "hi", "again"), nil); !errors.Is(err, apierrors.ErrInputNotSupported) {
		t.Fatalf("two messages to one-message model: got %v, want ErrInputNotSupported", err)
	}
	if _, err := service.Complete(ctx, request("mock/classifier", "hi"), nil); err != nil {
		t.Fatalf("one message to one-message model: %v", err)
	}
	if _, err := service.Complete(ctx, request("mock/undeclared", "hi", "again", "more"), nil); err != nil {
		t.Fatalf("model without a message cap: %v", err)
	}
}
