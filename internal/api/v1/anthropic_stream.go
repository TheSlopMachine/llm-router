package v1

// OpenAI-SSE → Anthropic-events stream translator for POST /v1/messages.
//
// router.CompleteStream writes OpenAI `data: {chunk}` lines into this
// writer; the translator re-emits Anthropic message_start / content_block_*
// / message_delta / message_stop events to the client. State is per stream:
// text, thinking and tool_use blocks open and close in arrival order.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// maxAnthropicToolBlocks bounds tool_use slots from upstream chunk indices.
const maxAnthropicToolBlocks = 128

// maxAnthropicToolArgumentBytes bounds the argument bytes of one tool call.
const maxAnthropicToolArgumentBytes = 1 << 20

type anthropicStreamWriter struct {
	w       io.Writer
	flusher interface{ Flush() }
	model   string

	started       bool
	messageID     string
	blockType     string // "", "text", "thinking", "tool_use"
	blockIndex    int    // Anthropic block index of the open block
	nextBlock     int    // next Anthropic block index to assign
	toolBlocks    map[int]int
	toolArgBytes  map[int]int
	openToolIndex int // OpenAI tool_calls index of the open tool block
	finishReason  string
	inputTokens   int
	outputTokens  int

	frames httpkit.SSEFrameSplitter
}

func newAnthropicStreamWriter(w io.Writer, flusher interface{ Flush() }, model string) *anthropicStreamWriter {
	return &anthropicStreamWriter{
		w:             w,
		flusher:       flusher,
		model:         model,
		toolBlocks:    map[int]int{},
		toolArgBytes:  map[int]int{},
		openToolIndex: -1,
	}
}

func (s *anthropicStreamWriter) emit(event string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
		return err
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return nil
}

// Write consumes OpenAI SSE bytes. Complete data frames are translated
// incrementally; a trailing partial frame stays buffered.
func (s *anthropicStreamWriter) Write(p []byte) (int, error) {
	if err := s.frames.Feed(p, s.handleFrame); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *anthropicStreamWriter) handleFrame(frame []byte) error {
	for _, line := range bytes.Split(frame, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}
		data := bytes.TrimPrefix(line, []byte("data: "))
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			return s.finish()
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

func (s *anthropicStreamWriter) handleChunk(chunk *models.StreamChunk) error {
	if !s.started {
		s.messageID = chunk.ID
		if s.messageID == "" {
			s.messageID = "msg_router"
		}
		// The router stamps every chunk with the answering model; a virtual
		// request therefore reports its member, not the virtual name.
		if chunk.Model != "" {
			s.model = chunk.Model
		}
		if chunk.Usage != nil {
			s.inputTokens = chunk.Usage.PromptTokens
		}
		if err := s.emit("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            s.messageID,
				"type":          "message",
				"role":          "assistant",
				"model":         s.model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage":         map[string]any{"input_tokens": s.inputTokens, "output_tokens": 0},
			},
		}); err != nil {
			return err
		}
		s.started = true
	}
	if chunk.Usage != nil {
		if chunk.Usage.PromptTokens > 0 {
			s.inputTokens = chunk.Usage.PromptTokens
		}
		if chunk.Usage.CompletionTokens > 0 {
			s.outputTokens = chunk.Usage.CompletionTokens
		}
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

func (s *anthropicStreamWriter) handleDelta(choice models.StreamChunkChoice) error {
	delta := choice.Delta
	if delta.ReasoningContent != "" {
		if err := s.openBlock("thinking", 0, "", ""); err != nil {
			return err
		}
		if err := s.emit("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.blockIndex,
			"delta": map[string]any{"type": "thinking_delta", "thinking": delta.ReasoningContent},
		}); err != nil {
			return err
		}
	}
	if delta.Content != "" {
		if err := s.openBlock("text", 0, "", ""); err != nil {
			return err
		}
		if err := s.emit("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.blockIndex,
			"delta": map[string]any{"type": "text_delta", "text": delta.Content},
		}); err != nil {
			return err
		}
	}
	for i, toolCall := range delta.ToolCalls {
		toolIndex := i
		if toolCall.Index != nil {
			toolIndex = *toolCall.Index
		}
		if toolIndex < 0 || toolIndex >= maxAnthropicToolBlocks {
			return fmt.Errorf("tool index %d is outside 0..%d", toolIndex, maxAnthropicToolBlocks-1)
		}
		if toolCall.ID != "" {
			if mapped, ok := s.toolBlocks[toolIndex]; !ok || s.blockType != "tool_use" || s.openToolIndex != toolIndex || s.blockIndex != mapped {
				if err := s.openBlock("tool_use", toolIndex, toolCall.ID, toolCall.Function.Name); err != nil {
					return err
				}
			}
		}
		if toolCall.Function.Arguments != "" {
			s.toolArgBytes[toolIndex] += len(toolCall.Function.Arguments)
			if s.toolArgBytes[toolIndex] > maxAnthropicToolArgumentBytes {
				return fmt.Errorf("tool arguments exceed %d bytes", maxAnthropicToolArgumentBytes)
			}
			targetBlock := -1
			if s.blockType == "tool_use" && s.openToolIndex == toolIndex {
				targetBlock = s.blockIndex
			} else if mapped, ok := s.toolBlocks[toolIndex]; ok {
				targetBlock = mapped
			}
			if targetBlock >= 0 {
				if err := s.emit("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": targetBlock,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": toolCall.Function.Arguments},
				}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// openBlock closes the current block (when the type changes) and opens a new
// one. A block of the same type stays open for consecutive deltas.
func (s *anthropicStreamWriter) openBlock(kind string, toolIndex int, toolID, toolName string) error {
	if s.blockType == kind && kind != "tool_use" {
		return nil
	}
	if s.blockType != "" {
		if err := s.emit("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": s.blockIndex,
		}); err != nil {
			return err
		}
		s.blockType = ""
	}
	s.blockIndex = s.nextBlock
	s.nextBlock++
	s.blockType = kind
	var contentBlock map[string]any
	switch kind {
	case "thinking":
		contentBlock = map[string]any{"type": "thinking", "thinking": ""}
	case "tool_use":
		contentBlock = map[string]any{"type": "tool_use", "id": toolID, "name": toolName, "input": map[string]any{}}
		s.toolBlocks[toolIndex] = s.blockIndex
		s.openToolIndex = toolIndex
	default:
		contentBlock = map[string]any{"type": "text", "text": ""}
	}
	return s.emit("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         s.blockIndex,
		"content_block": contentBlock,
	})
}

// finish closes the open block and terminates the message. Called on [DONE].
func (s *anthropicStreamWriter) finish() error {
	if !s.started {
		return nil
	}
	if s.blockType != "" {
		if err := s.emit("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": s.blockIndex,
		}); err != nil {
			return err
		}
		s.blockType = ""
	}
	stopReason := anthropicFinish(s.finishReason)
	if err := s.emit("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": s.outputTokens},
	}); err != nil {
		return err
	}
	return s.emit("message_stop", map[string]any{"type": "message_stop"})
}
