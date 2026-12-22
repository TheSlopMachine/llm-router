package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/batches"
)

// batchResult builds one JSONL-ready result line: succeeded carries the
// Anthropic message, errored carries the negotiated error shape.
func batchResult(customID string, message *models.AnthropicMessage) models.BatchResultLine {
	return models.BatchResultLine{
		CustomID: customID,
		Result: mustPayload(map[string]any{
			"type":    "succeeded",
			"message": message,
		}),
	}
}

func batchErrorResult(customID string, err error) models.BatchResultLine {
	re := apierrors.ToAPIError(err)
	body := map[string]any{"type": apierrors.AnthropicErrorType(re.Code), "message": err.Error()}
	if body["type"] == "api_error" {
		body["message"] = re.Code + ": " + err.Error()
	}
	return models.BatchResultLine{
		CustomID: customID,
		Result: mustPayload(map[string]any{
			"type":  "errored",
			"error": body,
		}),
	}
}

// mustBatchStore fails closed when the batch store stays unwired.
func (s *Service) mustBatchStore(operation string) error {
	if s.batchService == nil {
		err := errors.New("message batch store is not wired")
		s.debugFailure("Rejecting request without batch store",
			"operation", operation, "reason", "store_not_wired", "error", err)
		return err
	}
	return nil
}

// BatchEntryRecorder receives the outcome of one batch entry. Response is nil
// when err is set.
type BatchEntryRecorder func(ctx context.Context, start time.Time, model models.ModelId, response *models.ChatCompletionResponse, err error)

// CreateBatch validates the entries, executes each through the chat
// pipeline in order, and persists the ended batch. Execution is
// synchronous: the batch returns ended (or partially errored lines), never
// a deferred worker. Custom IDs must be unique within the batch. recordEntry,
// when set, receives the outcome of every entry that ran, each with a context that
// carries its own accounting report.
func (s *Service) CreateBatch(
	ctx context.Context,
	request *models.BatchCreateRequest,
	grant *models.Grant,
	recordEntry BatchEntryRecorder,
) (*models.BatchInfo, error) {
	if err := s.mustBatchStore("create_batch"); err != nil {
		return nil, err
	}
	if len(request.Requests) == 0 {
		return nil, invalidRequest("requests must not be empty")
	}
	seen := map[string]bool{}
	type parsed struct {
		entry   models.BatchEntry
		message *models.AnthropicMessageRequest
	}
	items := make([]parsed, 0, len(request.Requests))
	for _, entry := range request.Requests {
		if entry.CustomID == "" {
			return nil, invalidRequest("requests entry is missing custom_id")
		}
		if seen[entry.CustomID] {
			return nil, invalidRequest("duplicate custom_id in requests")
		}
		seen[entry.CustomID] = true
		var message models.AnthropicMessageRequest
		if err := json.Unmarshal(entry.Params, &message); err != nil {
			return nil, invalidRequest("requests entry params are not a message request")
		}
		if message.Model == "" {
			return nil, invalidRequest("requests entry is missing params.model")
		}
		if message.MaxTokens <= 0 {
			return nil, invalidRequest("requests entry is missing params.max_tokens")
		}
		if len(message.Messages) == 0 {
			return nil, invalidRequest("requests entry is missing params.messages")
		}
		items = append(items, parsed{entry: entry, message: &message})
	}
	record := &models.BatchRecord{
		ID:      models.NewBatchID(),
		Model:   models.ModelId(items[0].message.Model),
		Status:  batches.StatusInProgress,
		Entries: request.Requests,
	}
	for _, item := range items {
		chatRequest, err := item.message.ToChat()
		if err != nil {
			record.Results = append(record.Results, batchErrorResult(item.entry.CustomID, err))
			continue
		}
		start, entryCtx := time.Now(), accounting.WithReport(ctx)
		response, err := s.complete(entryCtx, chatRequest, grant, false)
		if recordEntry != nil {
			recordEntry(entryCtx, start, chatRequest.Model, response, err)
		}
		if err != nil {
			record.Results = append(record.Results, batchErrorResult(item.entry.CustomID, err))
			continue
		}
		record.Results = append(record.Results, batchResult(item.entry.CustomID, models.AnthropicMessageFromChat(response, item.message.Model)))
	}
	now := time.Now()
	record.Status = batches.StatusEnded
	record.EndedAt = &now
	if err := s.batchService.Create(ctx, record); err != nil {
		s.debugFailure("Persisting message batch fails",
			"operation", "create_batch", "detail", record.ID,
			"model", record.Model.String(), "count", len(record.Results),
			grant.LogAttribute(), "error", err)
		return nil, err
	}
	return record.ToBatchInfo("/v1/messages/batches/" + record.ID + "/results"), nil
}

// batchDenies verifies grant against the batch header model and every entry
// model so a restricted token cannot read or delete a multi-model batch via
// its first entry alone.
func (s *Service) batchDenies(grant *models.Grant, record *models.BatchRecord) error {
	if grant == nil || record == nil {
		return nil
	}
	if deny := s.grantDenies(grant, record.Model, ""); deny != nil {
		return deny
	}
	for _, entry := range record.Entries {
		var message struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(entry.Params, &message); err != nil {
			return fmt.Errorf("batch entry %q params are corrupt: %w", entry.CustomID, err)
		}
		if message.Model == "" {
			continue
		}
		if deny := s.grantDenies(grant, models.ModelId(message.Model), ""); deny != nil {
			return deny
		}
	}
	return nil
}

// GetBatch returns one stored batch.
func (s *Service) GetBatch(
	ctx context.Context,
	id string,
	grant *models.Grant,
) (*models.BatchInfo, error) {
	if err := s.mustBatchStore("get_batch"); err != nil {
		return nil, err
	}
	record, err := s.batchService.Get(ctx, id)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored message batch misses",
				"operation", "get_batch", "detail", id,
				grant.LogAttribute(), "error", err)
			return nil, compatNotFound("message batch", id)
		}
		s.debugFailure("Loading stored message batch fails",
			"operation", "get_batch", "detail", id,
			grant.LogAttribute(), "error", err)
		return nil, err
	}
	if deny := s.batchDenies(grant, record); deny != nil {
		return nil, deny
	}
	return record.ToBatchInfo("/v1/messages/batches/" + record.ID + "/results"), nil
}

// ListBatches returns stored batches visible to grant, oldest first.
func (s *Service) ListBatches(ctx context.Context, grant *models.Grant) ([]*models.BatchInfo, error) {
	if err := s.mustBatchStore("list_batches"); err != nil {
		return nil, err
	}
	records, err := s.batchService.List(ctx)
	if err != nil {
		s.debugFailure("Listing stored message batches fails",
			"operation", "list_batches", "error", err)
		return nil, err
	}
	output := make([]*models.BatchInfo, 0, len(records))
	for _, record := range records {
		if err := s.batchDenies(grant, record); err != nil {
			if errors.Is(err, apierrors.ErrProviderNotAllowed) || errors.Is(err, apierrors.ErrModelNotAllowed) {
				continue
			}
			return nil, err
		}
		output = append(output, record.ToBatchInfo("/v1/messages/batches/"+record.ID+"/results"))
	}
	return output, nil
}

// CancelBatch marks a non-terminal batch canceled. Synchronously executed
// batches are terminal, so cancel succeeds only on rows still open.
func (s *Service) CancelBatch(
	ctx context.Context,
	id string,
	grant *models.Grant,
) (*models.BatchInfo, error) {
	if err := s.mustBatchStore("cancel_batch"); err != nil {
		return nil, err
	}
	record, err := s.batchService.Get(ctx, id)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored message batch misses",
				"operation", "cancel_batch", "detail", id,
				grant.LogAttribute(), "error", err)
			return nil, compatNotFound("message batch", id)
		}
		s.debugFailure("Loading stored message batch fails",
			"operation", "cancel_batch", "detail", id,
			grant.LogAttribute(), "error", err)
		return nil, err
	}
	if deny := s.batchDenies(grant, record); deny != nil {
		return nil, deny
	}
	if record.Status == batches.StatusEnded || record.Status == batches.StatusCanceled {
		return nil, invalidRequest("message batch is already " + record.Status)
	}
	now := time.Now()
	record.Status = batches.StatusCanceled
	record.EndedAt = &now
	if err := s.batchService.Update(ctx, record); err != nil {
		s.debugFailure("Updating stored message batch fails",
			"operation", "cancel_batch", "detail", id,
			"model", record.Model.String(), "error", err)
		return nil, err
	}
	return record.ToBatchInfo("/v1/messages/batches/" + record.ID + "/results"), nil
}

// DeleteBatch removes a batch row after verifying grant allows every model in
// the batch. Missing rows return 404.
func (s *Service) DeleteBatch(ctx context.Context, id string, grant *models.Grant) error {
	if err := s.mustBatchStore("delete_batch"); err != nil {
		return err
	}
	record, err := s.batchService.Get(ctx, id)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored message batch misses",
				"operation", "delete_batch", "detail", id, "error", err)
			return compatNotFound("message batch", id)
		}
		s.debugFailure("Loading stored message batch fails",
			"operation", "delete_batch", "detail", id, "error", err)
		return err
	}
	if deny := s.batchDenies(grant, record); deny != nil {
		return deny
	}
	if err := s.batchService.Delete(ctx, id); err != nil {
		s.debugFailure("Deleting stored message batch fails",
			"operation", "delete_batch", "detail", id, "error", err)
		return err
	}
	return nil
}

// GetBatchResults renders stored results as JSONL.
func (s *Service) GetBatchResults(
	ctx context.Context,
	id string,
	grant *models.Grant,
) (string, error) {
	if err := s.mustBatchStore("get_batch_results"); err != nil {
		return "", err
	}
	record, err := s.batchService.Get(ctx, id)
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			s.debug("Loading stored message batch misses",
				"operation", "get_batch_results", "detail", id,
				grant.LogAttribute(), "error", err)
			return "", compatNotFound("message batch", id)
		}
		s.debugFailure("Loading stored message batch fails",
			"operation", "get_batch_results", "detail", id,
			grant.LogAttribute(), "error", err)
		return "", err
	}
	if deny := s.batchDenies(grant, record); deny != nil {
		return "", deny
	}
	return record.BatchResults(), nil
}
