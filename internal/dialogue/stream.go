package dialogue

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const maxAccumulatorLine = 4 << 20

type accumulatedCall struct {
	id        string
	callType  string
	name      strings.Builder
	arguments strings.Builder
}

// StreamAccumulator wraps an SSE writer, forwarding bytes unchanged while
// reconstructing the assistant message from complete data frames.
type StreamAccumulator struct {
	next      io.Writer
	pending   []byte
	content   strings.Builder
	calls     map[int]*accumulatedCall
	hasOutput bool
}

// NewStreamAccumulator returns a passive accumulator forwarding writes to next.
func NewStreamAccumulator(next io.Writer) *StreamAccumulator {
	return &StreamAccumulator{
		next:  next,
		calls: map[int]*accumulatedCall{},
	}
}

// Write forwards bytes untouched and parses complete SSE lines.
func (a *StreamAccumulator) Write(data []byte) (int, error) {
	if a.next != nil {
		written, err := a.next.Write(data)
		if err != nil {
			return written, err
		}
	}
	a.consume(data)
	return len(data), nil
}

// Flush parses any trailing buffered line without dropping bytes and forwards
// Flush when the wrapped writer supports it.
func (a *StreamAccumulator) Flush() {
	if len(a.pending) > 0 {
		a.parseLine(a.pending)
		a.pending = a.pending[:0]
	}
	if flusher, ok := a.next.(interface{ Flush() }); ok {
		flusher.Flush()
	}
}

// Message returns the reconstructed assistant message and whether any assistant
// output (content or tool call) was recorded.
func (a *StreamAccumulator) Message() (models.ChatMessage, bool) {
	if !a.hasOutput {
		return models.ChatMessage{}, false
	}
	message := models.ChatMessage{
		Role:    "assistant",
		Content: a.content.String(),
	}
	if len(a.calls) > 0 {
		indices := make([]int, 0, len(a.calls))
		for index := range a.calls {
			indices = append(indices, index)
		}
		sort.Ints(indices)
		message.ToolCalls = make([]models.ChatToolCall, 0, len(indices))
		for _, index := range indices {
			call := a.calls[index]
			callType := call.callType
			if callType == "" {
				callType = "function"
			}
			indexCopy := index
			message.ToolCalls = append(message.ToolCalls, models.ChatToolCall{
				Index: &indexCopy,
				ID:    call.id,
				Type:  callType,
				Function: models.ChatToolFunction{
					Name:      call.name.String(),
					Arguments: call.arguments.String(),
				},
			})
		}
	}
	return message, true
}

func (a *StreamAccumulator) consume(data []byte) {
	if len(a.pending) == 0 {
		for len(data) > 0 {
			newline := bytes.IndexByte(data, '\n')
			if newline < 0 {
				if len(data) <= maxAccumulatorLine {
					a.pending = append(a.pending, data...)
				}
				return
			}
			a.parseLine(data[:newline])
			data = data[newline+1:]
		}
		return
	}
	a.pending = append(a.pending, data...)
	for {
		newline := bytes.IndexByte(a.pending, '\n')
		if newline < 0 {
			break
		}
		a.parseLine(a.pending[:newline])
		a.pending = a.pending[newline+1:]
	}
	if len(a.pending) > maxAccumulatorLine {
		a.pending = a.pending[:0]
	}
}

func (a *StreamAccumulator) parseLine(line []byte) {
	trimmedLine := bytes.TrimSuffix(line, []byte{'\r'})
	payload, found := bytes.CutPrefix(trimmedLine, []byte("data: "))
	if !found {
		payload, found = bytes.CutPrefix(trimmedLine, []byte("data:"))
		if !found {
			return
		}
	}
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return
	}
	var chunk models.StreamChunk
	if err := json.Unmarshal(trimmed, &chunk); err != nil {
		return
	}
	for _, choice := range chunk.Choices {
		delta := choice.Delta
		if delta.Content != "" {
			a.content.WriteString(delta.Content)
			a.hasOutput = true
		}
		for _, toolCall := range delta.ToolCalls {
			index := 0
			if toolCall.Index != nil {
				index = *toolCall.Index
			}
			entry, exists := a.calls[index]
			if !exists {
				entry = &accumulatedCall{}
				a.calls[index] = entry
			}
			if toolCall.ID != "" {
				entry.id = toolCall.ID
			}
			if toolCall.Type != "" {
				entry.callType = toolCall.Type
			}
			if toolCall.Function.Name != "" {
				entry.name.WriteString(toolCall.Function.Name)
			}
			if toolCall.Function.Arguments != "" {
				entry.arguments.WriteString(toolCall.Function.Arguments)
			}
			a.hasOutput = true
		}
	}
}
