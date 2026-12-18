package dialogue

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

type memoryStoreEntry struct {
	value     any
	expiresAt time.Time
}

type memoryStore struct {
	mutex   sync.Mutex
	entries map[string]memoryStoreEntry
}

func newMemoryStore() *memoryStore {
	return &memoryStore{entries: map[string]memoryStoreEntry{}}
}

func (m *memoryStore) compositeKey(pluginID, scope, key string) string {
	return pluginID + "\x00" + scope + "\x00" + key
}

func (m *memoryStore) SetStorageSQLite(_ context.Context, pluginID, scope, key string, value any, timeToLive time.Duration) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.entries[m.compositeKey(pluginID, scope, key)] = memoryStoreEntry{
		value:     value,
		expiresAt: time.Now().Add(timeToLive),
	}
	return nil
}

func (m *memoryStore) GetStorageSQLite(_ context.Context, pluginID, scope, key string) (any, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	entry, ok := m.entries[m.compositeKey(pluginID, scope, key)]
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, nil
	}
	return entry.value, nil
}

func (m *memoryStore) TakeStorageSQLite(_ context.Context, pluginID, scope, key string) (any, time.Duration, bool, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	full := m.compositeKey(pluginID, scope, key)
	entry, ok := m.entries[full]
	if !ok {
		return nil, 0, false, nil
	}
	delete(m.entries, full)
	remaining := time.Until(entry.expiresAt)
	if remaining <= 0 {
		return nil, 0, false, nil
	}
	return entry.value, remaining, true, nil
}

func TestCanonicalFingerprintMatchesAcrossFormats(t *testing.T) {
	t.Parallel()
	turn1 := []models.ChatMessage{
		{Role: "developer", Content: "You are concise."},
		{Role: "user", ContentParts: []models.ChatMessageContentPart{{Type: "text", Text: "Find weather"}}},
	}
	reply1 := models.ChatMessage{
		Role:             "assistant",
		Content:          "  Checking now.  ",
		ReasoningContent: "internal thought",
		ToolCalls: []models.ChatToolCall{{
			ID:   "call-1",
			Type: "function",
			Function: models.ChatToolFunction{
				Name:      "weather",
				Arguments: `{"b": 2, "a": 1}`,
			},
		}},
	}
	_, requestHash1, hasAssistant1 := Fingerprint(turn1)
	if hasAssistant1 {
		t.Fatal("first turn must not report an assistant message")
	}
	extended := Extend(requestHash1, reply1).String()

	turn2 := []models.ChatMessage{
		{Role: "system", Content: "You are concise."},
		{Role: "user", Content: "Find weather"},
		{
			Role:    "assistant",
			Content: "Checking now.",
			ToolCalls: []models.ChatToolCall{{
				ID:   "call-1",
				Type: "function",
				Function: models.ChatToolFunction{
					Name:      "weather",
					Arguments: `{"a":1,"b":2}`,
				},
			}},
		},
		{Role: "tool", ToolCallID: "call-1", Content: "sunny"},
	}
	trimmed2, _, hasAssistant2 := Fingerprint(turn2)
	if !hasAssistant2 {
		t.Fatal("second turn must report an assistant message")
	}
	if trimmed2 != extended {
		t.Fatalf("trimmed hash %s does not match extended hash %s", trimmed2, extended)
	}
}

func TestTrackerAcquirePopBranchAndRollback(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	tracker := NewTracker(store, nil)
	ctx := context.Background()

	turn1 := []models.ChatMessage{{Role: "user", Content: "hello"}}
	session1 := tracker.Acquire(ctx, "", turn1)
	session1.SetCredential("openrouter", "credential-a")
	session1.SetPeer("node-1", "share-1")
	reply1 := models.ChatMessage{Role: "assistant", Content: "hi there"}
	session1.Commit(ctx, reply1)

	turn2 := []models.ChatMessage{
		{Role: "user", Content: "hello"},
		reply1,
		{Role: "user", Content: "next question"},
	}
	branchA := tracker.Acquire(ctx, "", turn2)
	if branchA.ID() != session1.ID() {
		t.Fatalf("branchA session = %s, want %s", branchA.ID(), session1.ID())
	}
	if branchA.Credential("openrouter") != "credential-a" {
		t.Fatalf("branchA credential = %q, want credential-a", branchA.Credential("openrouter"))
	}
	if nodeID, shareID := branchA.Peer(); nodeID != "node-1" || shareID != "share-1" {
		t.Fatalf("branchA peer = (%q, %q), want (node-1, share-1)", nodeID, shareID)
	}

	// A concurrent branch sees the prefix hash already popped and mints a new id.
	branchB := tracker.Acquire(ctx, "", turn2)
	if branchB.ID() == session1.ID() {
		t.Fatalf("concurrent branch must mint a distinct session id, both got %s", branchB.ID())
	}

	// Rolling back branchA restores the prefix hash for a client retry.
	branchA.Rollback(ctx)
	retry := tracker.Acquire(ctx, "", turn2)
	if retry.ID() != session1.ID() {
		t.Fatalf("retry after rollback = %s, want %s", retry.ID(), session1.ID())
	}
}

func TestTrackerExplicitSessionNormalizesAndPersists(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	tracker := NewTracker(store, nil)
	ctx := context.Background()

	expected := NormalizeSessionID("workspace-chat-42")
	if expected == "" || len(expected) != 36 {
		t.Fatalf("unexpected normalized session id %q", expected)
	}
	if got := NormalizeSessionID("workspace-chat-42"); got != expected {
		t.Fatalf("NormalizeSessionID must be deterministic: %q != %q", got, expected)
	}
	uuidValue := "123E4567-E89B-12D3-A456-426614174000"
	if got := NormalizeSessionID(uuidValue); got != strings.ToLower(uuidValue) {
		t.Fatalf("valid uuid should stay verbatim lowercase, got %q", got)
	}

	first := tracker.Acquire(ctx, "workspace-chat-42", []models.ChatMessage{{Role: "user", Content: "a"}})
	first.SetCredential("groq", "key-7")
	first.Commit(ctx, models.ChatMessage{Role: "assistant", Content: "b"})

	second := tracker.Acquire(ctx, "workspace-chat-42", []models.ChatMessage{{Role: "user", Content: "different"}})
	if second.ID() != expected {
		t.Fatalf("explicit session id = %q, want %q", second.ID(), expected)
	}
	if second.Credential("groq") != "key-7" {
		t.Fatalf("explicit session credential = %q, want key-7", second.Credential("groq"))
	}
}

func TestStreamAccumulatorReconstructsTextAndToolCalls(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	accumulator := NewStreamAccumulator(&output)
	frames := []string{
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"}}]}\n\n",
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n",
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"search\",\"arguments\":\"{\\\"q\\\":\"}}]}}]}\n\n",
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"go\\\"}\"}}]}}]}\n\n",
		"data: [DONE]\n\n",
	}
	for _, frame := range frames {
		if _, err := accumulator.Write([]byte(frame)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	accumulator.Flush()
	if output.String() != strings.Join(frames, "") {
		t.Fatalf("forwarded bytes altered")
	}
	message, ok := accumulator.Message()
	if !ok {
		t.Fatal("expected accumulated message")
	}
	if message.Content != "Hello" {
		t.Fatalf("content = %q, want Hello", message.Content)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].ID != "call_1" || message.ToolCalls[0].Function.Arguments != `{"q":"go"}` {
		t.Fatalf("unexpected tool calls: %#v", message.ToolCalls)
	}
}

func TestStreamAccumulatorReportsNoMessageOverCaps(t *testing.T) {
	t.Parallel()
	contentFrame := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + strings.Repeat("x", 1<<20) + "\"}}]}\n\n"
	argumentsFrame := "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"write\",\"arguments\":\"" + strings.Repeat("y", 1<<20) + "\"}}]}}]}\n\n"
	var callFrames strings.Builder
	for index := range maxAccumulatedCalls + 1 {
		fmt.Fprintf(&callFrames, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"call_%d\",\"function\":{\"name\":\"f\"}}]}}]}\n\n", index, index)
	}
	cases := map[string]string{
		"content":   strings.Repeat(contentFrame, maxAccumulatedOutput>>20+1),
		"arguments": strings.Repeat(argumentsFrame, maxAccumulatedOutput>>20+1),
		"calls":     callFrames.String(),
		"line":      "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + strings.Repeat("z", 2*httpkit.MaxSSEFrame) + "\"}}]}\n\n",
	}
	for name, stream := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			accumulator := NewStreamAccumulator(&output)
			// Writes of 1 MiB keep a long line partial across writes.
			for start := 0; start < len(stream); start += 1 << 20 {
				if _, err := accumulator.Write([]byte(stream[start:min(start+1<<20, len(stream))])); err != nil {
					t.Fatalf("write: %v", err)
				}
			}
			accumulator.Flush()
			if output.String() != stream {
				t.Fatal("forwarded bytes altered")
			}
			if _, ok := accumulator.Message(); ok {
				t.Fatal("a stream over a cap must report no message, so it is never committed")
			}
		})
	}
}
