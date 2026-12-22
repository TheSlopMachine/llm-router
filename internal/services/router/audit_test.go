package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestModelStampWriterCompactsPendingBuffer(t *testing.T) {
	var out bytes.Buffer
	writer := newModelStampWriter(&out, "mock/test")
	frame := `data: {"id":"1","model":"raw","choices":[]}` + "\n"
	half := len(frame) / 2
	for i := 0; i < 500; i++ {
		if _, err := writer.Write([]byte(frame[:half])); err != nil {
			t.Fatalf("write half: %v", err)
		}
		if _, err := writer.Write([]byte(frame[half:] + frame[:half])); err != nil {
			t.Fatalf("write split: %v", err)
		}
		if _, err := writer.Write([]byte(frame[half:])); err != nil {
			t.Fatalf("write rest: %v", err)
		}
	}
	writer.Flush()
	if cap(writer.pending) > 4096 {
		t.Fatalf("pending buffer cap grew to %d bytes, want <= 4096", cap(writer.pending))
	}
}

func TestModerateUsesModerationsEndpointGate(t *testing.T) {
	mock := &moderateMockAdapter{MockAdapter: testutil.NewMockAdapter("mock")}
	service := setupCompatRouter(t, mock)
	ctx := context.Background()
	if err := service.modelInfoService.PutSnapshot(ctx, "mock", []models.ModelInfo{
		{Name: "chat-only", Endpoints: []string{models.EndpointChatCompletions}},
	}, time.Now().UTC()); err != nil {
		t.Fatalf("put snapshot: %v", err)
	}
	_, err := service.Moderate(ctx, &models.ModerationRequest{Model: "mock/chat-only", Input: []string{"hi"}}, nil)
	if !errors.Is(err, apierrors.ErrEndpointNotSupported) {
		t.Fatalf("expected ErrEndpointNotSupported for chat-only model, got %v", err)
	}
}

func TestSubmitVideoPreviousJobChecksGrantAndProvider(t *testing.T) {
	service, credentialService, _, _ := setupVideoRouter(t)
	ctx := context.Background()
	addTranscribeCred(t, credentialService, "Cred 1")
	if _, err := service.providerService.Create(ctx, provider.CreateOptions{Name: "Other", TypeKey: "mock", Qualifier: "other"}); err != nil {
		t.Fatalf("create second provider: %v", err)
	}
	if _, err := credentialService.Add(ctx, credential.AddOptions{
		ProviderID: "mock:other",
		Label:      "Cred 2",
		Data:       map[string]any{"api_key": "test-key-2"},
	}); err != nil {
		t.Fatalf("add second cred: %v", err)
	}

	submission, err := service.SubmitVideo(ctx, videoRequest("mock/veo"), nil)
	if err != nil {
		t.Fatalf("submit failed: %v", err)
	}

	denyMock := &models.Grant{
		Subject:   models.GrantSubjectToken,
		SubjectID: "tok_other",
		Rules: models.AccessRules{
			AllowedProviders: []string{"mock:other"},
			AllowedModels:    []models.ModelId{"mock:other/veo"},
		},
	}
	continuation := videoRequest("mock:other/veo")
	continuation.PreviousJobID = submission.ID
	if _, err := service.SubmitVideo(ctx, continuation, denyMock); !errors.Is(err, apierrors.ErrProviderNotAllowed) {
		t.Fatalf("expected ErrProviderNotAllowed for disallowed previous_job_id, got %v", err)
	}

	// Even unrestricted callers cannot continue a job on a different provider.
	if _, err := service.SubmitVideo(ctx, continuation, nil); err == nil {
		t.Fatal("expected error continuing previous job on a different provider")
	}
}

func TestBatchesAndResponsesEnforceAllGrants(t *testing.T) {
	service := setupCompatRouter(t, nil)
	ctx := context.Background()
	batchInfo, err := service.CreateBatch(ctx, &models.BatchCreateRequest{Requests: []models.BatchEntry{
		{CustomID: "first", Params: json.RawMessage(`{"model":"mock/allowed","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`)},
		{CustomID: "second", Params: json.RawMessage(`{"model":"mock/secret","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`)},
	}}, nil, nil)
	if err != nil {
		t.Fatalf("create batch: %v", err)
	}

	onlyAllowed := &models.Grant{
		Subject:   models.GrantSubjectToken,
		SubjectID: "tok_partial",
		Rules: models.AccessRules{
			AllowedProviders: []string{"mock"},
			AllowedModels:    []models.ModelId{"mock/allowed"},
		},
	}

	if _, err := service.GetBatch(ctx, batchInfo.ID, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("GetBatch must deny multi-model batch, got %v", err)
	}
	if _, err := service.GetBatchResults(ctx, batchInfo.ID, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("GetBatchResults must deny multi-model batch, got %v", err)
	}
	if err := service.DeleteBatch(ctx, batchInfo.ID, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("DeleteBatch must deny multi-model batch, got %v", err)
	}
	listed, err := service.ListBatches(ctx, onlyAllowed)
	if err != nil || len(listed) != 0 {
		t.Fatalf("ListBatches must hide disallowed multi-model batch, got %d (%v)", len(listed), err)
	}

	secretResponse, err := service.CreateResponse(ctx, responseRequest("mock/secret", "top secret"), nil)
	if err != nil {
		t.Fatalf("create secret response: %v", err)
	}
	nextRequest := responseRequest("mock/allowed", "follow up")
	nextRequest.PreviousResponseID = secretResponse.ID
	if _, err := service.CreateResponse(ctx, nextRequest, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("CreateResponse must deny disallowed previous_response_id, got %v", err)
	}

	secretAssistant, err := service.CreateAssistant(ctx, &models.AssistantRequest{Model: "mock/secret", Instructions: "secret"})
	if err != nil {
		t.Fatalf("create secret assistant: %v", err)
	}
	assistants, err := service.ListAssistants(ctx, onlyAllowed)
	if err != nil || len(assistants) != 0 {
		t.Fatalf("ListAssistants must filter disallowed assistant, got %d (%v)", len(assistants), err)
	}
	if err := service.DeleteAssistant(ctx, secretAssistant.ID, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("DeleteAssistant must deny disallowed assistant, got %v", err)
	}
	thread, err := service.CreateThread(ctx, nil)
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if _, err := service.CreateThreadMessage(ctx, thread.ID, &models.ThreadMessageRequest{Role: "user", Content: json.RawMessage(`"hi"`)}, nil); err != nil {
		t.Fatalf("create message: %v", err)
	}
	if _, err := service.CreateRun(ctx, thread.ID, &models.RunRequest{AssistantID: secretAssistant.ID, Model: "mock/allowed"}, onlyAllowed); !errors.Is(err, apierrors.ErrModelNotAllowed) {
		t.Fatalf("CreateRun must deny disallowed assistant, got %v", err)
	}
	if _, err := service.CreateRun(ctx, thread.ID, &models.RunRequest{AssistantID: secretAssistant.ID}, nil); err != nil {
		t.Fatalf("unrestricted CreateRun failed: %v", err)
	}
	runs, err := service.ListRuns(ctx, thread.ID, onlyAllowed)
	if err != nil || len(runs) != 0 {
		t.Fatalf("ListRuns must filter disallowed run, got %d (%v)", len(runs), err)
	}
	messages, err := service.ListThreadMessages(ctx, thread.ID, onlyAllowed)
	if err != nil || len(messages) != 1 || messages[0].Role != "user" {
		t.Fatalf("ListThreadMessages must hide disallowed assistant reply, got %+v (%v)", messages, err)
	}

	// Corrupt batch entry params must fail closed under a token grant.
	corruptRecord := &models.BatchRecord{
		ID:      "batch_corrupt_audit",
		Model:   "mock/allowed",
		Status:  "ended",
		Entries: []models.BatchEntry{{CustomID: "bad", Params: json.RawMessage(`{not json`)}},
	}
	if err := service.batchService.Create(ctx, corruptRecord); err != nil {
		t.Fatalf("seed corrupt batch: %v", err)
	}
	if _, err := service.GetBatch(ctx, corruptRecord.ID, onlyAllowed); err == nil {
		t.Fatal("GetBatch must fail closed on corrupt batch entry params")
	}
	if err := service.DeleteBatch(ctx, corruptRecord.ID, onlyAllowed); err == nil {
		t.Fatal("DeleteBatch must fail closed on corrupt batch entry params")
	}
	if _, err := service.ListBatches(ctx, onlyAllowed); err == nil {
		t.Fatal("ListBatches must fail closed on corrupt batch entry params")
	}
}
