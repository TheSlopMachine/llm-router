package router

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// maxResponseHistoryHops and maxResponseHistoryBytes bound the
// previous_response_id walk so a cycle or a long chain cannot exhaust memory.
const (
	maxResponseHistoryHops  = 64
	maxResponseHistoryBytes = 32 << 20
)

// responseState is the conversation a Responses request continues.
type responseState struct {
	// request carries the whole conversation as its input, and turn only
	// what the client sent.
	request *models.ResponseRequest
	turn    json.RawMessage
	// previous is the stored response the request continues, or nil.
	previous *models.ResponseRecord
}

// upstreamResponse names a response the upstream stores.
type upstreamResponse struct {
	id           string
	providerID   string
	credentialID string
}

// responseState expands previous_response_id or conversation into the full
// input. The stored record of a response keeps only the input of its turn,
// so the history is the chain of previous responses.
func (s *Service) responseState(ctx context.Context, request *models.ResponseRequest, grant *models.Grant) (*responseState, error) {
	if request.PreviousResponseID != "" && request.ConversationID != "" {
		return nil, invalidRequest("previous_response_id and conversation cannot be used together")
	}
	state := &responseState{request: request, turn: request.Input}
	var history []json.RawMessage
	switch {
	case request.PreviousResponseID != "":
		seen := map[string]struct{}{}
		historyBytes := 0
		hops := 0
		for id := request.PreviousResponseID; id != ""; {
			if _, cycle := seen[id]; cycle {
				return nil, invalidRequest("previous_response_id forms a cycle")
			}
			seen[id] = struct{}{}
			hops++
			if hops > maxResponseHistoryHops {
				return nil, invalidRequest("previous_response_id chain is too long")
			}
			record, err := s.storedState(ctx, id, models.ResponseRecordResponse, grant)
			if err != nil {
				return nil, err
			}
			if state.previous == nil {
				state.previous = record
			}
			turn, err := responseTurn(record)
			if err != nil {
				return nil, err
			}
			for _, item := range turn {
				historyBytes += len(item)
			}
			if historyBytes > maxResponseHistoryBytes {
				return nil, invalidRequest("previous_response_id history is too large")
			}
			history = append(turn, history...)
			id = record.RefID
		}
	case request.ConversationID != "":
		record, err := s.storedState(ctx, request.ConversationID, models.ResponseRecordConversation, grant)
		if err != nil {
			return nil, err
		}
		if history, err = rawInputItems(record.Input); err != nil {
			return nil, err
		}
	}
	if len(history) == 0 {
		return state, nil
	}
	current, err := rawInputItems(request.Input)
	if err != nil {
		return nil, err
	}
	expanded := *request
	expanded.PreviousResponseID = ""
	expanded.Input = mustPayload(append(history, current...))
	state.request = &expanded
	return state, nil
}

// storedState loads a record a request continues.
func (s *Service) storedState(ctx context.Context, id string, kind models.ResponseRecordKind, grant *models.Grant) (*models.ResponseRecord, error) {
	record, err := s.responseService.Get(ctx, id, kind)
	if errors.Is(err, apierrors.ErrNotFound) {
		s.debug("Loading stored state misses", "operation", "create_response", "detail", id, grant.LogAttribute(), "error", err)
		return nil, compatNotFound(string(kind), id)
	}
	if err != nil {
		s.debugFailure("Loading stored state fails", "operation", "create_response", "detail", id, grant.LogAttribute(), "error", err)
		return nil, err
	}
	if deny := s.grantDenies(grant, record.Model, ""); deny != nil {
		return nil, deny
	}
	return record, nil
}

// native returns the request a native responses handler gets and the
// credentials it may use. A provider that keeps state itself continues its
// own response under the account that holds it. Everything else gets the
// whole conversation.
func (state *responseState) native(attempt BackendAttempt, descriptor *luaplugin.ProviderDescriptor) (*models.ResponseRequest, []string) {
	previous := state.previous
	if descriptor.ResponsesState != luaplugin.ResponsesStateUpstream || previous == nil || previous.UpstreamID == "" ||
		previous.UpstreamProviderID != attempt.Resolved.Instance.ID {
		return state.request, attempt.Allowed
	}
	allowed := attempt.Allowed
	if previous.UpstreamCredentialID != "" {
		if !slices.Contains(allowed, previous.UpstreamCredentialID) {
			return state.request, attempt.Allowed
		}
		allowed = []string{previous.UpstreamCredentialID}
	}
	continued := *state.request
	continued.Input = state.turn
	continued.PreviousResponseID = previous.UpstreamID
	return &continued, allowed
}

// respond runs the native responses handler of a provider and returns the
// response the upstream stored, if it keeps state.
func (s *Service) respond(ctx context.Context, attempt BackendAttempt, state *responseState, descriptor *luaplugin.ProviderDescriptor) (*models.ChatCompletionResponse, upstreamResponse, error) {
	request, allowed := state.native(attempt, descriptor)
	metadata := s.handlerMetadata(ctx, attempt.Resolved, request.Model, allowed)
	account := metadata.Record
	var stored upstreamResponse
	metadata.Record = func(used luaplugin.RequestRecord) {
		// Without the credential nobody knows which account holds the
		// response, and the next turn sends the history instead.
		known := used.CredentialID != "" || allowed == nil
		if descriptor.ResponsesState == luaplugin.ResponsesStateUpstream && used.UpstreamResponseID != "" && known {
			stored = upstreamResponse{id: used.UpstreamResponseID, providerID: attempt.Resolved.Instance.ID, credentialID: used.CredentialID}
		}
		account(used)
	}
	response, err := s.providerService.LuaService().Respond(ctx, metadata, request)
	return response, stored, err
}

// appendResponseTurn adds a finished turn to the conversation it belongs to.
func (s *Service) appendResponseTurn(ctx context.Context, request *models.ResponseRequest, output *models.ResponseObject, grant *models.Grant) error {
	turn, err := rawInputItems(request.Input)
	if err != nil {
		return err
	}
	// The record is read again: another turn may have finished meanwhile.
	record, err := s.storedState(ctx, request.ConversationID, models.ResponseRecordConversation, grant)
	if err != nil {
		return err
	}
	items, err := rawInputItems(record.Input)
	if err != nil {
		return err
	}
	record.Input = mustPayload(slices.Concat(items, turn, historyItems(output.Output)))
	if err := s.responseService.Update(ctx, record); err != nil {
		s.debugFailure("Updating stored conversation fails",
			"operation", "create_response", "detail", record.ID, grant.LogAttribute(), "error", err)
		return err
	}
	return nil
}

// responseTurn returns the items one stored response adds to the history:
// its input and its output.
func responseTurn(record *models.ResponseRecord) ([]json.RawMessage, error) {
	items, err := rawInputItems(record.Input)
	if err != nil {
		return nil, err
	}
	var output models.ResponseObject
	if err := decodePayload(record, &output); err != nil {
		return nil, err
	}
	return append(items, historyItems(output.Output)...), nil
}

// historyItems turns output items into input items. The ids are the
// router's own, so no upstream knows them.
func historyItems(output []models.ResponseOutputItem) []json.RawMessage {
	items := make([]json.RawMessage, 0, len(output))
	for _, item := range output {
		item.ID, item.Status, item.Text = "", "", ""
		items = append(items, mustPayload(item))
	}
	return items
}

// rawInputItems reads a Responses input as items, with every field the
// client sent. A string is one user message.
func rawInputItems(raw json.RawMessage) ([]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return []json.RawMessage{mustPayload(models.ResponseInputItem{Type: "message", Role: "user", Content: raw})}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, invalidRequest("input must be a string or an array of input items")
	}
	return items, nil
}
