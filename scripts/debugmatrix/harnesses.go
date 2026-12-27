package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const containerProxyURL = "http://127.0.0.1:18081"

type harnessSpec struct {
	Name          string
	Binary        string
	ModelID       string
	APIKey        string
	Model         modelInfo
	SessionID     string
	Prompt        string
	Resume        bool
	ReasoningHigh bool
}

type harnessTurnResult struct {
	SessionID string
	FinalText string
	ParseErr  string
	RawError  string
}

type harnessAdapter interface {
	name() string
	newSessionID() string
	prepare(ctx context.Context, agent *agentClient, spec harnessSpec) ([]string, error)
	command(spec harnessSpec) ([]string, string)
	parseOutput(stdout string) harnessTurnResult
}

func adapterFor(name string) (harnessAdapter, error) {
	switch name {
	case "agy":
		return agyAdapter{}, nil
	case "claude":
		return claudeAdapter{}, nil
	case "codex":
		return codexAdapter{}, nil
	case "opencode":
		return opencodeAdapter{}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q", name)
	}
}

func baseContainerEnv() []string {
	return []string{
		"HOME=/home/tester",
		"PATH=/home/tester/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=dumb",
		"NO_COLOR=1",
		"XDG_CONFIG_HOME=/home/tester/.config",
		"XDG_DATA_HOME=/home/tester/.local/share",
		"XDG_CACHE_HOME=/home/tester/.cache",
	}
}

type agyAdapter struct{}

func (agyAdapter) name() string         { return "agy" }
func (agyAdapter) newSessionID() string { return "" }

func (agyAdapter) prepare(ctx context.Context, agent *agentClient, spec harnessSpec) ([]string, error) {
	settings := map[string]any{
		"modelProvider": "gemini",
		"customModelsConfig": map[string]any{
			"customModels": map[string]any{
				spec.ModelID: map[string]any{
					"modelName": spec.ModelID,
					"label":     spec.ModelID,
				},
			},
		},
	}
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := agent.putFile(ctx, "/home/tester/.gemini/antigravity-cli/settings.json", encoded, 0o644); err != nil {
		return nil, err
	}
	return append(baseContainerEnv(),
		"GEMINI_API_KEY="+spec.APIKey,
		"GOOGLE_GEMINI_BASE_URL="+containerProxyURL,
	), nil
}

func (agyAdapter) command(spec harnessSpec) ([]string, string) {
	args := []string{
		"agy",
		"-p", spec.Prompt,
		"--output-format", "json",
		"--model", spec.ModelID,
		"--dangerously-skip-permissions",
		"--disable-slash-commands",
	}
	if spec.Resume && spec.SessionID != "" {
		args = append(args, "--conversation", spec.SessionID)
	}
	return args, ""
}

func (agyAdapter) parseOutput(stdout string) harnessTurnResult {
	var parsed struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &parsed); err != nil {
		return harnessTurnResult{ParseErr: fmt.Sprintf("decode agy output: %v", err)}
	}
	result := harnessTurnResult{
		SessionID: parsed.ConversationID,
		FinalText: parsed.Response,
	}
	if parsed.Status != "SUCCESS" {
		result.RawError = fmt.Sprintf("status=%s", parsed.Status)
		if parsed.Error != "" {
			result.RawError += ": " + parsed.Error
		}
	} else if parsed.Error != "" {
		result.RawError = parsed.Error
	}
	return result
}

type claudeAdapter struct{}

func (claudeAdapter) name() string         { return "claude" }
func (claudeAdapter) newSessionID() string { return randomUUID() }

func (claudeAdapter) prepare(_ context.Context, _ *agentClient, spec harnessSpec) ([]string, error) {
	env := append(baseContainerEnv(),
		"ANTHROPIC_BASE_URL="+containerProxyURL,
		"ANTHROPIC_API_KEY="+spec.APIKey,
		"CLAUDE_CONFIG_DIR=/home/tester/.claude",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_AUTOUPDATER=1",
	)
	// Leave ANTHROPIC_SMALL_FAST_MODEL unset so auxiliary haiku requests
	// surface naturally (for example as 404s) in the wire capture.
	if spec.ReasoningHigh {
		env = append(env, "CLAUDE_CODE_EFFORT_LEVEL=high")
	}
	return env, nil
}

func (claudeAdapter) command(spec harnessSpec) ([]string, string) {
	args := []string{
		"claude",
		"-p",
		"--dangerously-skip-permissions",
		"--output-format", "json",
		"--model", spec.ModelID,
	}
	if spec.Resume && spec.SessionID != "" {
		args = append(args, "--resume", spec.SessionID, spec.Prompt)
	} else {
		args = append(args, "--session-id", spec.SessionID, spec.Prompt)
	}
	return args, ""
}

func (claudeAdapter) parseOutput(stdout string) harnessTurnResult {
	var parsed struct {
		Subtype           string            `json:"subtype"`
		IsError           bool              `json:"is_error"`
		Result            string            `json:"result"`
		SessionID         string            `json:"session_id"`
		PermissionDenials []json.RawMessage `json:"permission_denials"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &parsed); err != nil {
		return harnessTurnResult{ParseErr: fmt.Sprintf("decode claude output: %v", err)}
	}
	result := harnessTurnResult{
		SessionID: parsed.SessionID,
		FinalText: parsed.Result,
	}
	if parsed.IsError || parsed.Subtype != "success" {
		result.RawError = fmt.Sprintf("subtype=%s is_error=%v", parsed.Subtype, parsed.IsError)
		if parsed.Result != "" {
			result.RawError += ": " + trimString(parsed.Result, 300)
		}
	} else if len(parsed.PermissionDenials) > 0 {
		result.RawError = fmt.Sprintf("permission denials: %d", len(parsed.PermissionDenials))
	}
	return result
}

type codexAdapter struct{}

func (codexAdapter) name() string         { return "codex" }
func (codexAdapter) newSessionID() string { return "" }

func (codexAdapter) prepare(ctx context.Context, agent *agentClient, spec harnessSpec) ([]string, error) {
	var config strings.Builder
	fmt.Fprintf(&config, "model = %q\n", spec.ModelID)
	config.WriteString("model_provider = \"llm-router\"\n")
	config.WriteString("sandbox_mode = \"danger-full-access\"\n")
	config.WriteString("approval_policy = \"never\"\n")
	if spec.ReasoningHigh {
		config.WriteString("model_reasoning_effort = \"xhigh\"\n")
	}
	config.WriteString("\n[model_providers.llm-router]\n")
	config.WriteString("name = \"llm-router\"\n")
	fmt.Fprintf(&config, "base_url = %q\n", containerProxyURL+"/v1")
	config.WriteString("env_key = \"LLM_ROUTER_API_KEY\"\n")
	config.WriteString("wire_api = \"responses\"\n")
	if err := agent.putFile(ctx, "/home/tester/.codex/config.toml", []byte(config.String()), 0o644); err != nil {
		return nil, err
	}
	return append(baseContainerEnv(),
		"CODEX_HOME=/home/tester/.codex",
		"LLM_ROUTER_API_KEY="+spec.APIKey,
	), nil
}

func (codexAdapter) command(spec harnessSpec) ([]string, string) {
	if spec.Resume && spec.SessionID != "" {
		return []string{"codex", "exec", "resume", spec.SessionID, "--skip-git-repo-check", "--json", "-"}, spec.Prompt
	}
	return []string{"codex", "exec", "--skip-git-repo-check", "--json", "-"}, spec.Prompt
}

func (codexAdapter) parseOutput(stdout string) harnessTurnResult {
	var result harnessTurnResult
	var lastError string
	completed := false
	scanner := bufio.NewScanner(bytes.NewBufferString(stdout))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Message  string `json:"message"`
			Item     struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			result.ParseErr = fmt.Sprintf("decode codex event: %v", err)
			continue
		}
		switch event.Type {
		case "thread.started":
			result.SessionID = event.ThreadID
		case "item.completed":
			if event.Item.Type == "agent_message" {
				result.FinalText = event.Item.Text
			}
		case "turn.completed":
			completed = true
		case "turn.failed":
			result.RawError = trimString(line, 400)
		case "error":
			lastError = trimString(line, 400)
		}
	}
	if !completed && result.RawError == "" {
		if lastError != "" {
			result.RawError = lastError
		} else {
			result.RawError = "turn did not complete"
		}
	}
	return result
}

type opencodeAdapter struct{}

func (opencodeAdapter) name() string         { return "opencode" }
func (opencodeAdapter) newSessionID() string { return "" }

func (opencodeAdapter) prepare(_ context.Context, _ *agentClient, spec harnessSpec) ([]string, error) {
	inputModalities := []string{"text"}
	modelEntry := map[string]any{
		"name": spec.ModelID,
	}
	if spec.Model.supportsVision() {
		inputModalities = append(inputModalities, "image")
		modelEntry["attachment"] = true
	}
	modelEntry["modalities"] = map[string]any{
		"input":  inputModalities,
		"output": []string{"text"},
	}
	if spec.ReasoningHigh {
		modelEntry["options"] = map[string]any{
			"reasoningEffort": "high",
		}
	}
	configuration := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			"llm-router": map[string]any{
				"npm":     "@ai-sdk/openai-compatible",
				"name":    "llm-router",
				"options": map[string]any{"baseURL": containerProxyURL + "/v1", "apiKey": spec.APIKey},
				"models":  map[string]any{spec.ModelID: modelEntry},
			},
		},
		"model":      "llm-router/" + spec.ModelID,
		"permission": map[string]any{"*": "allow"},
	}
	encoded, err := json.Marshal(configuration)
	if err != nil {
		return nil, err
	}
	return append(baseContainerEnv(),
		"OPENCODE_CONFIG_CONTENT="+string(encoded),
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
	), nil
}

func (opencodeAdapter) command(spec harnessSpec) ([]string, string) {
	args := []string{
		"opencode",
		"run",
		"--format", "json",
		"--dir", "/work",
		"-m", "llm-router/" + spec.ModelID,
	}
	if spec.Resume && spec.SessionID != "" {
		args = append(args, "-s", spec.SessionID)
	}
	args = append(args, spec.Prompt)
	return args, ""
}

func (opencodeAdapter) parseOutput(stdout string) harnessTurnResult {
	var result harnessTurnResult
	var finishReason string
	var textParts []string
	scanner := bufio.NewScanner(bytes.NewBufferString(stdout))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionID"`
			Error     any    `json:"error"`
			Part      struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Reason string `json:"reason"`
				Tool   string `json:"tool"`
				State  struct {
					Status string `json:"status"`
					Error  string `json:"error"`
				} `json:"state"`
			} `json:"part"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			result.ParseErr = fmt.Sprintf("decode opencode event: %v", err)
			continue
		}
		if event.SessionID != "" {
			result.SessionID = event.SessionID
		}
		switch event.Type {
		case "text":
			if event.Part.Text != "" {
				textParts = append(textParts, event.Part.Text)
			}
		case "error":
			raw, _ := json.Marshal(event.Error)
			result.RawError = trimString(string(raw), 400)
		case "step_finish":
			finishReason = event.Part.Reason
		}
	}
	result.FinalText = strings.Join(textParts, "\n")
	if result.RawError == "" && finishReason != "stop" {
		result.RawError = fmt.Sprintf("step finished with reason %q, want stop", finishReason)
	}
	return result
}

func randomUUID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}
