package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// antigravityDriver runs `agy` in headless JSON print mode against the router's
// Gemini API (/v1beta/models/...:streamGenerateContent). Isolated HOME holds
// .gemini/antigravity-cli/settings.json with modelProvider="gemini".
type antigravityDriver struct{}

func (antigravityDriver) name() string         { return "antigravity" }
func (antigravityDriver) binary() string       { return "agy" }
func (antigravityDriver) bareModel() string    { return "antigravity-harness" }
func (antigravityDriver) newSessionID() string { return "" }

func (antigravityDriver) prepare(layout runLayout, target routerTarget) ([]string, error) {
	settingsDirectory := filepath.Join(layout.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(settingsDirectory, 0o755); err != nil {
		return nil, err
	}
	configuration := map[string]any{
		"modelProvider": "gemini",
		"customModelsConfig": map[string]any{
			"customModels": map[string]any{
				target.routerModel: map[string]any{
					"modelName": target.routerModel,
					"label":     target.routerModel,
				},
			},
		},
	}
	raw, err := json.MarshalIndent(configuration, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(settingsDirectory, "settings.json"), raw, 0o644); err != nil {
		return nil, err
	}
	return []string{
		"GEMINI_API_KEY=" + target.token(),
		"GOOGLE_GEMINI_BASE_URL=" + target.baseURL(),
	}, nil
}

func (antigravityDriver) initialArguments(turn turnRequest) []string {
	return []string{
		"-p", turn.prompt,
		"--output-format", "json",
		"--model", turn.routerModel,
		"--dangerously-skip-permissions",
		"--disable-slash-commands",
	}
}

func (antigravityDriver) resumeArguments(turn turnRequest) []string {
	return []string{
		"-p", turn.prompt,
		"--conversation", turn.sessionID,
		"--output-format", "json",
		"--model", turn.routerModel,
		"--dangerously-skip-permissions",
		"--disable-slash-commands",
	}
}

// antigravityResult is the single JSON object `agy -p --output-format json` emits.
type antigravityResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Response       string `json:"response"`
	Error          string `json:"error"`
}

func (antigravityDriver) parseTurn(stdout []byte, expectedSessionID string) (turnOutcome, error) {
	var result antigravityResult
	if err := json.Unmarshal(stdout, &result); err != nil {
		return turnOutcome{}, fmt.Errorf("decode antigravity output: %w", err)
	}
	if result.Status != "SUCCESS" {
		if result.Error != "" {
			return turnOutcome{}, fmt.Errorf("antigravity ended with status %q: %s", result.Status, result.Error)
		}
		return turnOutcome{}, fmt.Errorf("antigravity ended with status %q", result.Status)
	}
	if result.Error != "" {
		return turnOutcome{}, fmt.Errorf("antigravity reported error: %s", result.Error)
	}
	if result.ConversationID == "" {
		return turnOutcome{}, fmt.Errorf("antigravity reported no conversation id")
	}
	if expectedSessionID != "" && result.ConversationID != expectedSessionID {
		return turnOutcome{}, fmt.Errorf("antigravity conversation %q, want %q", result.ConversationID, expectedSessionID)
	}
	return turnOutcome{sessionID: result.ConversationID, finalText: result.Response}, nil
}
