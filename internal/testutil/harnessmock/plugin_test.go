package harnessmock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// pluginSource is the harness mock plugin under test, relative to this package.
var pluginSource = filepath.Join("..", "..", "..", "test", "harness", "plugins", "harness-mock.lua")

type logEntry struct {
	severity string
	message  string
	keys     map[string]string
}

// logCapture keeps the plugin's own log entries. Every harness-mock entry has a
// run key. The router's own entries have none and are skipped.
type logCapture struct {
	mu      *sync.Mutex
	entries *[]logEntry
	attrs   []slog.Attr
}

func (capture logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (capture logCapture) Handle(_ context.Context, record slog.Record) error {
	keys := map[string]string{}
	for _, attr := range capture.attrs {
		keys[attr.Key] = attr.Value.String()
	}
	record.Attrs(func(attr slog.Attr) bool {
		keys[attr.Key] = attr.Value.String()
		return true
	})
	if _, ok := keys["run"]; !ok {
		return nil
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	*capture.entries = append(*capture.entries, logEntry{
		severity: strings.ToLower(record.Level.String()),
		message:  record.Message,
		keys:     keys,
	})
	return nil
}

func (capture logCapture) WithAttrs(attrs []slog.Attr) slog.Handler {
	capture.attrs = append(append([]slog.Attr{}, capture.attrs...), attrs...)
	return capture
}

func (capture logCapture) WithGroup(string) slog.Handler { return capture }

// pluginRuntime runs the plugin in the real plugin service.
type pluginRuntime struct {
	service *luaplugin.Service
	logs    []logEntry
}

func newPluginRuntime(t *testing.T) *pluginRuntime {
	t.Helper()
	source, err := os.ReadFile(pluginSource)
	if err != nil {
		t.Fatalf("read the plugin: %v", err)
	}
	runtime := &pluginRuntime{}
	logger := slog.New(logCapture{mu: &sync.Mutex{}, entries: &runtime.logs})
	service, err := luaplugin.New(testutil.SetupTestSQLite(t), logger)
	if err != nil {
		t.Fatalf("start the plugin service: %v", err)
	}
	runtime.service = service
	if _, err := service.Install(context.Background(), luaplugin.InstallRequest{Source: source}); err != nil {
		t.Fatalf("install the plugin: %v", err)
	}
	return runtime
}

// decodeRequest turns a request map into the router's request and its call meta.
func decodeRequest(t *testing.T, request map[string]any) (luaplugin.HandlerMeta, *models.ChatCompletionRequest) {
	t.Helper()
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode the request: %v", err)
	}
	var decoded models.ChatCompletionRequest
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode the request: %v", err)
	}
	return luaplugin.HandlerMeta{TypeKey: "harness-mock", Model: decoded.Model}, &decoded
}

// complete runs one chat call. It returns the completion or the failure.
func (runtime *pluginRuntime) complete(t *testing.T, request map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	meta, decoded := decodeRequest(t, request)
	response, err := runtime.service.Complete(context.Background(), meta, decoded)
	if err != nil {
		var failure *models.ProviderError
		if !errors.As(err, &failure) {
			t.Fatalf("complete: %v", err)
		}
		return nil, map[string]any{"message": failure.Message, "code": failure.Code}
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("encode the completion: %v", err)
	}
	var completion map[string]any
	if err := json.Unmarshal(encoded, &completion); err != nil {
		t.Fatalf("decode the completion: %v", err)
	}
	return completion, nil
}

// stream runs one streamed chat call and returns its chunks.
func (runtime *pluginRuntime) stream(t *testing.T, request map[string]any) []map[string]any {
	t.Helper()
	meta, decoded := decodeRequest(t, request)
	decoded.Stream = true
	var output bytes.Buffer
	if err := runtime.service.CompleteStream(context.Background(), meta, decoded, &output); err != nil {
		t.Fatalf("stream: %v", err)
	}
	var chunks []map[string]any
	for _, line := range strings.Split(output.String(), "\n") {
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("decode the chunk %q: %v", data, err)
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

func (runtime *pluginRuntime) modelNames(t *testing.T) []string {
	t.Helper()
	_, descriptor, err := runtime.service.ProviderDescriptor("harness-mock")
	if err != nil {
		t.Fatalf("read the provider: %v", err)
	}
	var names []string
	for _, raw := range descriptor.StaticModels {
		var model struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &model); err != nil {
			t.Fatalf("decode the model %s: %v", raw, err)
		}
		names = append(names, model.Name)
	}
	sort.Strings(names)
	return names
}

func chatRequest(modelName string, toolNames []string, messages []any) map[string]any {
	tools := make([]any, 0, len(toolNames))
	for _, name := range toolNames {
		tools = append(tools, map[string]any{
			"type":     "function",
			"function": map[string]any{"name": name, "parameters": map[string]any{"type": "object"}},
		})
	}
	return map[string]any{
		"model":    "harness-mock/" + modelName,
		"messages": messages,
		"tools":    tools,
	}
}

func userTurn(text string) map[string]any {
	return map[string]any{"role": "user", "content": text}
}

func assistantText(text string) map[string]any {
	return map[string]any{"role": "assistant", "content": text}
}

func assistantCall(callID, toolName, arguments string) map[string]any {
	return map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"id":       callID,
			"type":     "function",
			"function": map[string]any{"name": toolName, "arguments": arguments},
		}},
	}
}

func toolTurn(callID, output string) map[string]any {
	return map[string]any{"role": "tool", "tool_call_id": callID, "content": output}
}

func assistantMessageOf(t *testing.T, completion map[string]any) map[string]any {
	t.Helper()
	choices, ok := completion["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices: %+v", completion)
	}
	message, ok := choices[0].(map[string]any)["message"].(map[string]any)
	if !ok {
		t.Fatalf("message: %+v", choices[0])
	}
	return message
}

// toolCallOf returns the single tool call of a completion.
func toolCallOf(t *testing.T, completion map[string]any) (string, string, string) {
	t.Helper()
	calls, ok := assistantMessageOf(t, completion)["tool_calls"].([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("expected one tool call: %+v", completion)
	}
	call := calls[0].(map[string]any)
	function := call["function"].(map[string]any)
	return call["id"].(string), function["name"].(string), function["arguments"].(string)
}

func replyTextOf(t *testing.T, completion map[string]any) string {
	t.Helper()
	text, ok := assistantMessageOf(t, completion)["content"].(string)
	if !ok {
		t.Fatalf("reply has no content: %+v", completion)
	}
	return text
}

func argumentsOf(t *testing.T, arguments string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		t.Fatalf("arguments are not JSON: %v (%s)", err, arguments)
	}
	return decoded
}

func failureReasonOf(t *testing.T, failure map[string]any) string {
	t.Helper()
	if failure == nil {
		t.Fatalf("expected a terminal error, got success")
	}
	message, _ := failure["message"].(string)
	return message
}

func TestAuxiliaryRequestWithoutToolsAnswersText(t *testing.T) {
	runtime := newPluginRuntime(t)
	completion, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", nil,
		[]any{userTurn("Generate a title for this conversation: PHASE 1 run=ci-1")}))
	if failure != nil {
		t.Fatalf("auxiliary request failed: %+v", failure)
	}
	if got := replyTextOf(t, completion); got != "harness-mock auxiliary" {
		t.Fatalf("auxiliary reply: %q", got)
	}
}

func TestPhaseOneIssuesShellCallThenCompletes(t *testing.T) {
	runtime := newPluginRuntime(t)
	start := []any{userTurn("PHASE 1 run=ci-1: start")}

	completion, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Read", "Write", "Bash"}, start))
	if failure != nil {
		t.Fatalf("phase 1 call failed: %+v", failure)
	}
	callID, name, arguments := toolCallOf(t, completion)
	if name != "Bash" || callID != "harness_p1_m1" {
		t.Fatalf("call: id=%s name=%s", callID, name)
	}
	if command, _ := argumentsOf(t, arguments)["command"].(string); !strings.Contains(command, "phase1.txt") {
		t.Fatalf("command: %q", command)
	}

	history := append(start, assistantCall(callID, name, arguments), toolTurn(callID, "phase-1 ok\n"))
	completion, failure = runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Read", "Write", "Bash"}, history))
	if failure != nil {
		t.Fatalf("phase 1 completion failed: %+v", failure)
	}
	if got := replyTextOf(t, completion); got != "PHASE 1 COMPLETE" {
		t.Fatalf("reply: %q", got)
	}
}

func TestToolResultFromAnotherPhaseFails(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{
		userTurn("PHASE 1 run=ci-1: start"),
		assistantCall("harness_p2_m1", "Bash", `{"command":"true"}`),
		toolTurn("harness_p2_m1", "phase-1 ok\n"),
	}
	_, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
	if reason := failureReasonOf(t, failure); !strings.Contains(reason, "tool_result_phase_mismatch") {
		t.Fatalf("expected phase mismatch, got %q", reason)
	}
}

func TestMissingExpectedOutputFails(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{
		userTurn("PHASE 1 run=ci-1: start"),
		assistantCall("harness_p1_m1", "Bash", `{"command":"true"}`),
		toolTurn("harness_p1_m1", "nothing useful"),
	}
	_, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
	if reason := failureReasonOf(t, failure); !strings.Contains(reason, "expected_output_missing") {
		t.Fatalf("expected missing output, got %q", reason)
	}
}

func TestTrailingUserTextAfterValidResultCompletes(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{
		userTurn("PHASE 3 run=ci-9: start"),
		assistantCall("harness_p3_m1", "Bash", `{"command":"true"}`),
		toolTurn("harness_p3_m1", "phase-1 ok\nphase-2 ok\n"),
		userTurn("reminder: answer with the phase token"),
	}
	completion, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
	if failure != nil {
		t.Fatalf("idempotent completion failed: %+v", failure)
	}
	if got := replyTextOf(t, completion); got != "HARNESS-MOCK-OK" {
		t.Fatalf("reply: %q", got)
	}
}

func TestTrailingUserTextWithoutValidResultIssuesCall(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{
		userTurn("PHASE 3 run=ci-9: start"),
		assistantCall("harness_p3_m1", "Bash", `{"command":"true"}`),
		toolTurn("harness_p3_m1", "nothing useful"),
		userTurn("reminder: answer with the phase token"),
	}
	completion, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
	if failure != nil {
		t.Fatalf("call after invalid result failed: %+v", failure)
	}
	if _, name, _ := toolCallOf(t, completion); name != "Bash" {
		t.Fatalf("expected a new Bash call, got tool %s", name)
	}
}

func TestRepeatedCallsTripLoopGuard(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{userTurn("PHASE 1 run=ci-1: start")}
	request := chatRequest("claude-sonnet-4-5", []string{"Bash"}, history)
	for attempt := 1; attempt <= 2; attempt++ {
		if _, failure := runtime.complete(t, request); failure != nil {
			t.Fatalf("attempt %d should still issue a call: %+v", attempt, failure)
		}
	}
	_, failure := runtime.complete(t, request)
	if reason := failureReasonOf(t, failure); !strings.Contains(reason, "tool_call_repeated") {
		t.Fatalf("third attempt should trip the loop guard, got %q", reason)
	}
}

func TestCodexProfileArgumentsFollowTheAdvertisedTool(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{userTurn("PHASE 1 run=ci-1: start")}

	completion, failure := runtime.complete(t, chatRequest("codex-harness", []string{"write_stdin", "exec_command"}, history))
	if failure != nil {
		t.Fatalf("exec_command call failed: %+v", failure)
	}
	_, name, arguments := toolCallOf(t, completion)
	if name != "exec_command" {
		t.Fatalf("tool: %s", name)
	}
	if _, ok := argumentsOf(t, arguments)["cmd"].(string); !ok {
		t.Fatalf("exec_command takes cmd: %s", arguments)
	}

	runtime = newPluginRuntime(t)
	completion, failure = runtime.complete(t, chatRequest("codex-harness", []string{"shell"}, history))
	if failure != nil {
		t.Fatalf("shell call failed: %+v", failure)
	}
	_, name, arguments = toolCallOf(t, completion)
	command, ok := argumentsOf(t, arguments)["command"].([]any)
	if name != "shell" || !ok || len(command) != 3 || command[0] != "bash" || command[1] != "-lc" {
		t.Fatalf("shell takes a command array: name=%s args=%s", name, arguments)
	}
}

func TestOpenCodeProfileArgumentsUseCommandString(t *testing.T) {
	runtime := newPluginRuntime(t)
	completion, failure := runtime.complete(t, chatRequest("opencode-harness", []string{"read", "bash"},
		[]any{userTurn("PHASE 1 run=ci-1: start")}))
	if failure != nil {
		t.Fatalf("bash call failed: %+v", failure)
	}
	_, name, arguments := toolCallOf(t, completion)
	if command, _ := argumentsOf(t, arguments)["command"].(string); name != "bash" || command == "" {
		t.Fatalf("bash call: name=%s args=%s", name, arguments)
	}
}

func TestAntigravityProfileArgumentsUseCommandLine(t *testing.T) {
	runtime := newPluginRuntime(t)
	completion, failure := runtime.complete(t, chatRequest("antigravity-harness", []string{"read_file", "run_command"},
		[]any{userTurn("PHASE 1 run=ci-1: start")}))
	if failure != nil {
		t.Fatalf("run_command call failed: %+v", failure)
	}
	_, name, arguments := toolCallOf(t, completion)
	decoded := argumentsOf(t, arguments)
	if command, _ := decoded["CommandLine"].(string); name != "run_command" || command == "" {
		t.Fatalf("run_command call: name=%s args=%s", name, arguments)
	}
	if wait, _ := decoded["WaitMsBeforeAsync"].(float64); wait != 10000 {
		t.Fatalf("WaitMsBeforeAsync = %v, want 10000", decoded["WaitMsBeforeAsync"])
	}
	if summary, _ := decoded["toolSummary"].(string); summary == "" {
		t.Fatalf("toolSummary missing: %s", arguments)
	}
}

func TestUnknownModelAndMissingShellToolFail(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{userTurn("PHASE 1 run=ci-1: start")}

	_, failure := runtime.complete(t, chatRequest("gpt-unknown", []string{"Bash"}, history))
	if reason := failureReasonOf(t, failure); !strings.Contains(reason, "unknown_model") {
		t.Fatalf("unknown model: %q", reason)
	}
	_, failure = runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Read"}, history))
	if reason := failureReasonOf(t, failure); !strings.Contains(reason, "shell_tool_missing") {
		t.Fatalf("missing shell tool: %q", reason)
	}
}

func TestEveryDeclaredModelHasAShellProfile(t *testing.T) {
	declared := newPluginRuntime(t).modelNames(t)
	want := []string{"antigravity-harness", "claude-sonnet-4-5", "codex-harness", "limited", "opencode-harness"}
	if !reflect.DeepEqual(declared, want) {
		t.Fatalf("declared models: got %v want %v", declared, want)
	}
	tools := map[string]string{
		"antigravity-harness": "run_command",
		"claude-sonnet-4-5":   "Bash",
		"codex-harness":       "exec_command",
		"opencode-harness":    "bash",
	}
	for _, modelName := range declared {
		if modelName == "limited" {
			continue
		}
		runtime := newPluginRuntime(t)
		completion, failure := runtime.complete(t, chatRequest(modelName, []string{tools[modelName]},
			[]any{userTurn("PHASE 1 run=ci-1: start")}))
		if failure != nil {
			t.Fatalf("%s has no working profile: %+v", modelName, failure)
		}
		if _, name, _ := toolCallOf(t, completion); name != tools[modelName] {
			t.Fatalf("%s: tool %s", modelName, name)
		}
	}
}

func TestStreamEmitsToolCallChunksInOrder(t *testing.T) {
	runtime := newPluginRuntime(t)
	chunks := runtime.stream(t, chatRequest("codex-harness", []string{"exec_command"},
		[]any{userTurn("PHASE 1 run=ci-1: start")}))
	if len(chunks) != 3 {
		t.Fatalf("chunk count: %d", len(chunks))
	}
	opening := chunks[0]["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if opening["id"] != "harness_p1_m1" || opening["function"].(map[string]any)["name"] != "exec_command" {
		t.Fatalf("opening chunk: %+v", opening)
	}
	if _, ok := argumentsOf(t, opening["function"].(map[string]any)["arguments"].(string))["cmd"].(string); !ok {
		t.Fatalf("argument chunk: %s", opening["function"])
	}
	finish := chunks[1]["choices"].([]any)[0].(map[string]any)
	if finish["finish_reason"] != "tool_calls" || chunks[2]["usage"] == nil {
		t.Fatalf("finish and usage chunks: %+v", chunks[1:])
	}
}

func TestStreamEmitsTextChunks(t *testing.T) {
	runtime := newPluginRuntime(t)
	history := []any{
		userTurn("PHASE 1 run=ci-1: start"),
		assistantCall("harness_p1_m1", "Bash", `{"command":"true"}`),
		toolTurn("harness_p1_m1", "phase-1 ok\n"),
	}
	chunks := runtime.stream(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
	if len(chunks) != 3 {
		t.Fatalf("chunk count: %d", len(chunks))
	}
	delta := chunks[0]["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["content"] != "PHASE 1 COMPLETE" {
		t.Fatalf("text chunk: %+v", delta)
	}
	if chunks[1]["choices"].([]any)[0].(map[string]any)["finish_reason"] != "stop" {
		t.Fatalf("finish chunk: %+v", chunks[1])
	}
}

// TestThreePhaseScenarioPerHarness drives the full scenario the way a harness does:
// each phase adds a user turn, the model issues one shell call, the harness returns
// the shell output, and the model answers with the phase token.
func TestThreePhaseScenarioPerHarness(t *testing.T) {
	scenarios := []struct {
		model string
		tools []string
		shell string
	}{
		{model: "claude-sonnet-4-5", tools: []string{"Read", "Write", "Bash"}, shell: "Bash"},
		{model: "codex-harness", tools: []string{"exec_command", "write_stdin", "view_image"}, shell: "exec_command"},
		{model: "opencode-harness", tools: []string{"bash", "edit", "glob", "grep", "read", "write"}, shell: "bash"},
		{model: "antigravity-harness", tools: []string{"read_file", "write_file", "run_command"}, shell: "run_command"},
	}
	outputs := []string{"phase-1 ok\n", "phase-1 ok\nphase-2 ok\n", "phase-1 ok\nphase-2 ok\n"}
	replies := []string{"PHASE 1 COMPLETE", "PHASE 2 COMPLETE", "HARNESS-MOCK-OK"}

	for _, scenario := range scenarios {
		t.Run(scenario.model, func(t *testing.T) {
			runtime := newPluginRuntime(t)
			history := []any{userTurn("PHASE 1 run=ci-7: start")}
			seenCallIDs := map[string]bool{}

			for phase := 1; phase <= 3; phase++ {
				if phase > 1 {
					history = append(history, userTurn(fmt.Sprintf("PHASE %d run=ci-7: continue", phase)))
				}
				request := chatRequest(scenario.model, scenario.tools, history)
				completion, failure := runtime.complete(t, request)
				if failure != nil {
					t.Fatalf("phase %d call failed: %+v", phase, failure)
				}
				callID, name, arguments := toolCallOf(t, completion)
				if name != scenario.shell || seenCallIDs[callID] {
					t.Fatalf("phase %d: tool %s id %s (seen before: %v)", phase, name, callID, seenCallIDs[callID])
				}
				seenCallIDs[callID] = true
				history = append(history, assistantCall(callID, name, arguments), toolTurn(callID, outputs[phase-1]))

				completion, failure = runtime.complete(t, chatRequest(scenario.model, scenario.tools, history))
				if failure != nil {
					t.Fatalf("phase %d completion failed: %+v", phase, failure)
				}
				if got := replyTextOf(t, completion); got != replies[phase-1] {
					t.Fatalf("phase %d reply: %q", phase, got)
				}
				history = append(history, assistantText(replies[phase-1]))
			}

			var sequence []string
			var callMessages []int
			for _, entry := range runtime.logs {
				if entry.severity == "error" {
					t.Fatalf("unexpected error log: %+v", entry)
				}
				if entry.keys["run"] != "ci-7" {
					t.Fatalf("log without run key: %+v", entry)
				}
				sequence = append(sequence, entry.keys["phase"]+":"+entry.keys["step"])
				if entry.keys["step"] == "call" {
					var count int
					fmt.Sscanf(entry.keys["messages"], "%d", &count)
					callMessages = append(callMessages, count)
				}
			}
			wantSequence := []string{"1:call", "1:complete", "2:call", "2:complete", "3:call", "3:complete"}
			if !reflect.DeepEqual(sequence, wantSequence) {
				t.Fatalf("phase log sequence: got %v want %v", sequence, wantSequence)
			}
			for index := 1; index < len(callMessages); index++ {
				if callMessages[index] <= callMessages[index-1] {
					t.Fatalf("history did not grow across phases: %v", callMessages)
				}
			}
		})
	}
}

func TestExtendedHarnessScenarios(t *testing.T) {
	t.Run("limited model returns 429 insufficient_quota", func(t *testing.T) {
		runtime := newPluginRuntime(t)
		_, failure := runtime.complete(t, chatRequest("limited", []string{"Bash"}, []any{userTurn("PHASE 1 run=ci-10: start")}))
		if failure == nil || failure["code"] != "insufficient_quota" {
			t.Fatalf("expected insufficient_quota, got %+v", failure)
		}
	})

	t.Run("parallel-tools issues two calls and completes", func(t *testing.T) {
		runtime := newPluginRuntime(t)
		start := []any{userTurn("PHASE 1 run=ci-11 SCENARIO=parallel-tools: go")}
		completion, failure := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, start))
		if failure != nil {
			t.Fatalf("parallel call: %+v", failure)
		}
		calls := assistantMessageOf(t, completion)["tool_calls"].([]any)
		if len(calls) != 2 {
			t.Fatalf("expected 2 parallel tool calls, got %d", len(calls))
		}
		history := append(start,
			assistantMessageOf(t, completion),
			toolTurn("harness_par_a", "par-a\n"),
			toolTurn("harness_par_b", "par-b\n"),
		)
		completion, failure = runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
		if failure != nil || replyTextOf(t, completion) != "PARALLEL-TOOLS-OK" {
			t.Fatalf("parallel completion: %+v %+v", completion, failure)
		}
	})

	t.Run("chained-tools runs two sequential calls", func(t *testing.T) {
		runtime := newPluginRuntime(t)
		history := []any{userTurn("PHASE 1 run=ci-12 SCENARIO=chained-tools: go")}
		c1, f1 := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
		if f1 != nil {
			t.Fatalf("step 1: %+v", f1)
		}
		id1, name1, args1 := toolCallOf(t, c1)
		history = append(history, assistantCall(id1, name1, args1), toolTurn(id1, "chain-1\n"))
		c2, f2 := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
		if f2 != nil {
			t.Fatalf("step 2: %+v", f2)
		}
		id2, name2, args2 := toolCallOf(t, c2)
		history = append(history, assistantCall(id2, name2, args2), toolTurn(id2, "chain-2\n"))
		c3, f3 := runtime.complete(t, chatRequest("claude-sonnet-4-5", []string{"Bash"}, history))
		if f3 != nil || replyTextOf(t, c3) != "CHAINED-TOOLS-OK" {
			t.Fatalf("chained complete: %+v %+v", c3, f3)
		}
	})

	t.Run("retry-429 fails first then succeeds", func(t *testing.T) {
		runtime := newPluginRuntime(t)
		req := chatRequest("claude-sonnet-4-5", []string{"Bash"}, []any{userTurn("PHASE 1 run=ci-13 SCENARIO=retry-429: go")})
		_, failure := runtime.complete(t, req)
		if failure == nil || failure["code"] != "rate_limit" {
			t.Fatalf("expected rate_limit on first attempt, got %+v", failure)
		}
		completion, failure := runtime.complete(t, req)
		if failure != nil || replyTextOf(t, completion) != "RETRY-429-OK" {
			t.Fatalf("expected RETRY-429-OK on second attempt, got %+v %+v", completion, failure)
		}
	})

	t.Run("thinking-stream fragments tool arguments", func(t *testing.T) {
		runtime := newPluginRuntime(t)
		chunks := runtime.stream(t, chatRequest("codex-harness", []string{"exec_command"}, []any{userTurn("PHASE 1 run=ci-14 SCENARIO=thinking-stream: go")}))
		if len(chunks) != 5 {
			t.Fatalf("expected 5 chunks (reasoning, arg part 1, arg part 2, finish, usage), got %d", len(chunks))
		}
	})
}
