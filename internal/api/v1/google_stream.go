package v1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// maxGooglePendingTools bounds tool call slots allocated from upstream chunk
// indices so a malformed or hostile stream cannot panic or exhaust memory.
const maxGooglePendingTools = 128

// maxGoogleToolArgumentBytes bounds the buffered arguments of one tool call.
const maxGoogleToolArgumentBytes = 1 << 20

type googlePendingTool struct {
	id               string
	name             string
	arguments        strings.Builder
	thoughtSignature string
}

// googleStreamWriter translates OpenAI SSE chunks into Gemini
// GenerateContentResponse frames (either SSE ?alt=sse or streamed JSON array),
// optionally wrapped in {"response": ...} for /v1internal:streamGenerateContent.
type googleStreamWriter struct {
	w            io.Writer
	flusher      interface{ Flush() }
	model        string
	sse          bool
	wrapInternal bool

	responseID     string
	finishReason   string
	usage          *models.ChatCompletionUsage
	pendingTools   []*googlePendingTool
	wroteAny       bool
	wroteArrayOpen bool
	finished       bool
	frames         httpkit.SSEFrameSplitter
}

func newGoogleStreamWriter(w io.Writer, flusher interface{ Flush() }, model string, sse, wrapInternal bool) *googleStreamWriter {
	return &googleStreamWriter{
		w:            w,
		flusher:      flusher,
		model:        model,
		sse:          sse,
		wrapInternal: wrapInternal,
	}
}

func (s *googleStreamWriter) Write(p []byte) (int, error) {
	if err := s.frames.Feed(p, s.handleFrame); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *googleStreamWriter) handleFrame(frame []byte) error {
	for _, line := range bytes.Split(frame, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}
		data := bytes.TrimPrefix(line, []byte("data: "))
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			return s.Finish()
		}
		var chunk models.StreamChunk
		if err := json.Unmarshal(data, &chunk); err != nil {
			continue
		}
		if err := s.handleChunk(&chunk); err != nil {
			return err
		}
	}
	return nil
}

func (s *googleStreamWriter) handleChunk(chunk *models.StreamChunk) error {
	if s.responseID == "" && chunk.ID != "" {
		s.responseID = chunk.ID
	}
	if chunk.Model != "" {
		s.model = chunk.Model
	}
	if chunk.Usage != nil {
		s.usage = chunk.Usage
	}
	for _, choice := range chunk.Choices {
		if err := s.handleDelta(choice); err != nil {
			return err
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			s.finishReason = *choice.FinishReason
		}
	}
	return nil
}

func (s *googleStreamWriter) handleDelta(choice models.StreamChunkChoice) error {
	delta := choice.Delta
	var parts []models.GooglePart

	if delta.ReasoningContent != "" || delta.Content != "" {
		parts = append(parts, s.drainPendingTools()...)
	}
	if delta.ReasoningContent != "" {
		parts = append(parts, models.GooglePart{
			Thought: true,
			Text:    delta.ReasoningContent,
		})
	}
	if delta.Content != "" {
		parts = append(parts, models.GooglePart{
			Text: delta.Content,
		})
	}

	if len(parts) > 0 {
		if err := s.emitResponse(parts, ""); err != nil {
			return err
		}
	}

	for i, toolCall := range delta.ToolCalls {
		toolIndex := i
		if toolCall.Index != nil {
			toolIndex = *toolCall.Index
		}
		if toolIndex < 0 || toolIndex >= maxGooglePendingTools {
			continue
		}
		if toolCall.ID != "" {
			if toolIndex < len(s.pendingTools) && s.pendingTools[toolIndex].id != "" && s.pendingTools[toolIndex].id != toolCall.ID {
				flushed := s.drainPendingTools()
				if len(flushed) > 0 {
					if err := s.emitResponse(flushed, ""); err != nil {
						return err
					}
				}
			}
			for len(s.pendingTools) <= toolIndex {
				s.pendingTools = append(s.pendingTools, &googlePendingTool{})
			}
			s.pendingTools[toolIndex].id = toolCall.ID
			s.pendingTools[toolIndex].name = toolCall.Function.Name
			if signature := models.ExtractGoogleThoughtSignature(toolCall.ExtraContent); signature != "" {
				s.pendingTools[toolIndex].thoughtSignature = signature
			}
		}
		if toolCall.Function.Arguments != "" && toolIndex < len(s.pendingTools) {
			pending := s.pendingTools[toolIndex]
			if pending.arguments.Len()+len(toolCall.Function.Arguments) > maxGoogleToolArgumentBytes {
				return fmt.Errorf("tool arguments exceed %d bytes", maxGoogleToolArgumentBytes)
			}
			pending.arguments.WriteString(toolCall.Function.Arguments)
		}
	}
	return nil
}

func (s *googleStreamWriter) drainPendingTools() []models.GooglePart {
	if len(s.pendingTools) == 0 {
		return nil
	}
	parts := make([]models.GooglePart, 0, len(s.pendingTools))
	for _, pending := range s.pendingTools {
		if pending == nil || (pending.id == "" && pending.name == "") {
			continue
		}
		args := map[string]any{}
		if rawArgs := strings.TrimSpace(pending.arguments.String()); rawArgs != "" {
			var parsed map[string]any
			if err := json.Unmarshal([]byte(rawArgs), &parsed); err == nil && parsed != nil {
				args = parsed
			}
		}
		parts = append(parts, models.GooglePart{
			ThoughtSignature: pending.thoughtSignature,
			FunctionCall: &models.GoogleFunctionCall{
				ID:   pending.id,
				Name: pending.name,
				Args: args,
			},
		})
	}
	s.pendingTools = nil
	return parts
}

// Finish flushes any buffered tool calls, final finishReason, usageMetadata,
// and closes a JSON array stream when alt=sse is not set. Safe to call twice.
func (s *googleStreamWriter) Finish() error {
	if s.finished {
		return nil
	}
	s.finished = true
	if err := s.frames.End(s.handleFrame); err != nil {
		return err
	}
	parts := s.drainPendingTools()
	if s.wroteAny || len(parts) > 0 || s.finishReason != "" || s.usage != nil {
		if parts == nil {
			parts = []models.GooglePart{}
		}
		finishReason := models.GoogleFinishReason(s.finishReason)
		if err := s.emitResponseWithUsage(parts, finishReason, models.GoogleUsageMetadataFromChat(s.usage)); err != nil {
			return err
		}
	}
	if !s.sse {
		if !s.wroteArrayOpen {
			if _, err := s.w.Write([]byte("[]")); err != nil {
				return err
			}
		} else if _, err := s.w.Write([]byte("]")); err != nil {
			return err
		}
		s.flush()
	}
	return nil
}

func (s *googleStreamWriter) emitResponse(parts []models.GooglePart, finishReason string) error {
	return s.emitResponseWithUsage(parts, finishReason, nil)
}

func (s *googleStreamWriter) emitResponseWithUsage(parts []models.GooglePart, finishReason string, usage *models.GoogleUsageMetadata) error {
	payload := &models.GoogleGenerateContentResponse{
		Candidates: []models.GoogleCandidate{
			{
				Content: models.GoogleContent{
					Role:  "model",
					Parts: parts,
				},
				FinishReason: finishReason,
				Index:        0,
			},
		},
		UsageMetadata: usage,
		ModelVersion:  s.model,
		ResponseID:    s.responseID,
	}
	var envelope any = payload
	if s.wrapInternal {
		envelope = &models.GoogleInternalResponse{Response: payload}
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	return s.writeRawFrame(raw)
}

func (s *googleStreamWriter) writeRawFrame(raw []byte) error {
	if s.sse {
		if _, err := fmt.Fprintf(s.w, "data: %s\n\n", raw); err != nil {
			return err
		}
		s.wroteAny = true
		s.flush()
		return nil
	}
	if !s.wroteArrayOpen {
		if _, err := s.w.Write([]byte("[")); err != nil {
			return err
		}
		s.wroteArrayOpen = true
	} else {
		if _, err := s.w.Write([]byte(",\n")); err != nil {
			return err
		}
	}
	if _, err := s.w.Write(raw); err != nil {
		return err
	}
	s.wroteAny = true
	s.flush()
	return nil
}

// writeStreamError writes a Google-shaped error frame after streaming started.
func (s *googleStreamWriter) writeStreamError(streamErr error) {
	apiError := apierrors.ToAPIError(streamErr)
	googleHTTP := apierrors.GoogleStatus(apiError.Code, apiError.Status)
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    googleHTTP,
			"message": WireMessage(streamErr),
			"status":  apierrors.GoogleErrorStatus(apiError.Code),
		},
	})
	_ = s.writeRawFrame(payload)
	if !s.sse && s.wroteArrayOpen && !s.finished {
		s.finished = true
		_, _ = s.w.Write([]byte("]"))
		s.flush()
	}
}

func (s *googleStreamWriter) flush() {
	if s.flusher != nil {
		s.flusher.Flush()
	}
}
