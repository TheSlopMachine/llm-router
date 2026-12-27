package main

import (
	"context"
	"strings"
	"testing"
)

func TestHarnessOutputParsers(t *testing.T) {
	agyOut := (agyAdapter{}).parseOutput(`{"conversation_id":"c1","status":"SUCCESS","response":"done"}`)
	if agyOut.SessionID != "c1" || agyOut.RawError != "" || agyOut.FinalText != "done" {
		t.Fatalf("unexpected agy parse: %+v", agyOut)
	}

	claudeOut := (claudeAdapter{}).parseOutput(`{"subtype":"success","is_error":false,"result":"ok","session_id":"s1","permission_denials":[]}`)
	if claudeOut.SessionID != "s1" || claudeOut.RawError != "" {
		t.Fatalf("unexpected claude parse: %+v", claudeOut)
	}

	codexOut := (codexAdapter{}).parseOutput("{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}\n{\"type\":\"turn.completed\"}\n")
	if codexOut.SessionID != "t1" || codexOut.RawError != "" || codexOut.FinalText != "ok" {
		t.Fatalf("unexpected codex parse: %+v", codexOut)
	}

	ocOut := (opencodeAdapter{}).parseOutput("{\"type\":\"text\",\"sessionID\":\"o1\",\"part\":{\"text\":\"hi\"}}\n{\"type\":\"step_finish\",\"sessionID\":\"o1\",\"part\":{\"reason\":\"stop\"}}\n")
	if ocOut.SessionID != "o1" || ocOut.RawError != "" || ocOut.FinalText != "hi" {
		t.Fatalf("unexpected opencode parse: %+v", ocOut)
	}
}

func TestClaudeAndOpencodeEnv(t *testing.T) {
	claudeEnv, err := (claudeAdapter{}).prepare(context.Background(), nil, harnessSpec{
		ModelID: "google/gemini-2.5-flash",
		APIKey:  "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range claudeEnv {
		if strings.HasPrefix(entry, "ANTHROPIC_SMALL_FAST_MODEL=") {
			t.Fatalf("ANTHROPIC_SMALL_FAST_MODEL must remain unset")
		}
	}

	ocEnv, err := (opencodeAdapter{}).prepare(context.Background(), nil, harnessSpec{
		ModelID: "google/gemini-2.5-flash",
		APIKey:  "k",
		Model:   modelInfo{InputModalities: []string{"text", "image"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ocEnv, "\n")
	if !strings.Contains(joined, `"attachment":true`) || !strings.Contains(joined, `"image"`) {
		t.Fatalf("expected vision modalities in OPENCODE_CONFIG_CONTENT: %s", joined)
	}
}
