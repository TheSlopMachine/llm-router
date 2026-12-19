package dialogue

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

const (
	// maxAccumulatedOutput bounds the content, tool names and tool arguments
	// one stream accumulates.
	maxAccumulatedOutput = 8 << 20
	// maxAccumulatedCalls bounds the tool calls one stream accumulates; the
	// upstream picks the call indices.
	maxAccumulatedCalls = 128
)

type accumulatedCall struct {
	id        string
	callType  string
	name      strings.Builder
	arguments strings.Builder
}

// StreamAccumulator wraps an SSE writer, forwarding bytes unchanged while
// reconstructing the assistant message from complete data frames.
type StreamAccumulator struct {
	next        io.Writer
	pending     []byte
	content     strings.Builder
	calls       map[int]*accumulatedCall
	outputBytes int
	hasOutput   bool
	// overflowed marks a stream the accumulator could not record in full.
	// Message then reports no message: a truncated dialogue must never be
	// committed, because its hash would not match the client's next request.
	overflowed bool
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
// output (content or tool call) was recorded in full.
func (a *StreamAccumulator) Message() (models.ChatMessage, bool) {
	if !a.hasOutput || a.overflowed {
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
	if a.overflowed {
		return
	}
	if len(a.pending) == 0 {
		for len(data) > 0 && !a.overflowed {
			newline := bytes.IndexByte(data, '\n')
			if newline < 0 {
				if len(data) > httpkit.MaxSSEFrame {
					a.overflow()
					return
				}
				a.pending = append(a.pending, data...)
				return
			}
			a.parseLine(data[:newline])
			data = data[newline+1:]
		}
		return
	}
	a.pending = append(a.pending, data...)
	consumed := 0
	for !a.overflowed {
		newline := bytes.IndexByte(a.pending[consumed:], '\n')
		if newline < 0 {
			break
		}
		line := a.pending[consumed : consumed+newline]
		consumed += newline + 1
		a.parseLine(line)
	}
	if a.overflowed {
		return
	}
	if consumed > 0 {
		remaining := copy(a.pending, a.pending[consumed:])
		a.pending = a.pending[:remaining]
	}
	if len(a.pending) > httpkit.MaxSSEFrame {
		a.overflow()
	}
}

// overflow marks the stream as not recorded in full and releases what it
// holds.
func (a *StreamAccumulator) overflow() {
	a.overflowed = true
	a.pending = nil
	a.content = strings.Builder{}
	a.calls = map[int]*accumulatedCall{}
}

// reserve accounts size more output bytes and reports whether they fit.
func (a *StreamAccumulator) reserve(size int) bool {
	a.outputBytes += size
	if a.outputBytes > maxAccumulatedOutput {
		a.overflow()
		return false
	}
	return true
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
			if !a.reserve(len(delta.Content)) {
				return
			}
			a.content.WriteString(delta.Content)
			a.hasOutput = true
		}
		for _, toolCall := range delta.ToolCalls {
			index := 0
			if toolCall.Index != nil {
				index = *toolCall.Index
			}
			if !a.reserve(len(toolCall.Function.Name) + len(toolCall.Function.Arguments)) {
				return
			}
			entry, exists := a.calls[index]
			if !exists {
				if len(a.calls) >= maxAccumulatedCalls {
					a.overflow()
					return
				}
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
