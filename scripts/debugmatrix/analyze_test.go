package main

import (
	"testing"
)

func TestAnalyzeCellDetectorsAndVerdicts(t *testing.T) {
	// Zero tools + dropped tool-result image + reasoning 400.
	cell := cellResult{
		Resolved: resolvedTarget{
			ModelID: "codex/gpt-6-luna",
			Model: modelInfo{
				Name:            "gpt-6-luna",
				Capabilities:    []string{"tools", "reasoning"},
				InputModalities: []string{"text", "image"},
			},
		},
		Wire: []wireExchange{
			{Index: 1, Phase: "core", Protocol: "openai-responses", Path: "/v1/responses", ToolCount: 0, StatusCode: 200, HasUsage: true, EmittedTools: []capturedToolCall{{Name: "read_file", Arguments: `{"path":"/work/blind.png"}`}}},
			{Index: 2, Phase: "reasoning", Protocol: "openai-responses", Path: "/v1/responses", StatusCode: 400, ErrorSummary: "reasoning_effort xhigh is not supported"},
		},
	}
	analyzeCell(&cell)
	if cell.Verdict != "FAIL" {
		t.Fatalf("expected FAIL verdict, got %s", cell.Verdict)
	}
	assertHasFinding(t, cell.Findings, "ZERO_TOOLS_DECLARED")
	assertHasFinding(t, cell.Findings, "TOOL_RESULT_IMAGE_MISSING_ON_WIRE")
	assertHasFinding(t, cell.Findings, "REASONING_PARAM_REJECTED")

	// Pure upstream 429 classifies as UPSTREAM_LIMIT.
	limited := cellResult{
		Resolved: resolvedTarget{ModelID: "opencode/hy4-flash-free"},
		CoreExec: execResponse{ExitCode: 1},
		Wire: []wireExchange{
			{Index: 1, Phase: "core", Protocol: "anthropic-messages", Path: "/v1/messages", ToolCount: 5, StatusCode: 429, ErrorSummary: "Free usage limit reached"},
		},
	}
	analyzeCell(&limited)
	if limited.Verdict != "UPSTREAM_LIMIT" {
		t.Fatalf("expected UPSTREAM_LIMIT verdict, got %s (findings=%+v)", limited.Verdict, limited.Findings)
	}

	// Clean pass with only auxiliary 404 classifies as WARN.
	warned := cellResult{
		Resolved: resolvedTarget{ModelID: "google/gemini-2.5-flash", Model: modelInfo{Name: "gemini-2.5-flash", Capabilities: []string{"tools"}}},
		Probes:   []probeResult{{Name: "create_file", Status: probePass}},
		Wire: []wireExchange{
			{Index: 1, Phase: "core", Protocol: "anthropic-messages", Path: "/v1/messages", Model: "google/gemini-2.5-flash", ToolCount: 4, StatusCode: 200, HasUsage: true},
			{Index: 2, Phase: "core", Protocol: "anthropic-messages", Path: "/v1/messages", Model: "claude-haiku-4-5", StatusCode: 404, ErrorSummary: "model not found"},
			{Index: 3, Phase: "deny", Protocol: "anthropic-messages", Path: "/v1/messages", Model: "google/gemini-2.5-flash", InlineSystem: true, StatusCode: 403, ErrorSummary: "provider not allowed"},
		},
	}
	analyzeCell(&warned)
	if warned.Verdict != "WARN" {
		t.Fatalf("expected WARN verdict, got %s (findings=%+v)", warned.Verdict, warned.Findings)
	}
	assertHasFinding(t, warned.Findings, "AUXILIARY_REQUEST_FAILED")
	for _, item := range warned.Findings {
		if item.Code == "INLINE_SYSTEM_ROLE" {
			t.Fatalf("deny phase 403 must not trigger INLINE_SYSTEM_ROLE: %+v", warned.Findings)
		}
	}
}

func assertHasFinding(t *testing.T, findings []finding, code string) {
	t.Helper()
	for _, item := range findings {
		if item.Code == code {
			return
		}
	}
	t.Fatalf("expected finding %q in %+v", code, findings)
}

func TestAnalyzeCellAvoidsFalsePositives(t *testing.T) {
	cell := cellResult{
		Resolved: resolvedTarget{
			ModelID: "codex/gpt-5.6-luna",
			Model: modelInfo{
				Name:            "gpt-5.6-luna",
				Capabilities:    []string{"tools"},
				InputModalities: []string{"text", "image"},
			},
		},
		Probes: []probeResult{{Name: "blind_vision", Status: probePass}},
		Wire: []wireExchange{
			{
				Index:           1,
				Phase:           "core",
				Protocol:        "openai-responses",
				Path:            "/v1/responses",
				ToolCount:       0,
				AdditionalTools: 8,
				InlineSystem:    true,
				StatusCode:      429,
				ErrorSummary:    "rate_limit reached",
			},
			{
				Index:          2,
				Phase:          "core",
				Protocol:       "openai-responses",
				Path:           "/v1/responses",
				ToolCount:      0,
				ToolResultImgs: 1,
				InlineSystem:   true,
				StatusCode:     200,
				HasUsage:       true,
				EmittedTools: []capturedToolCall{
					{Name: "exec", Arguments: `await tools.view_image({path: "/work/blind.png"})`},
					{Name: "exec_command", Arguments: `python3 -c 'data = {"errors": ["read /work/blind.png denied"], "visual_guess": "red circle"}; open("/work/result.json", "w")'`},
				},
			},
		},
	}
	analyzeCell(&cell)
	for _, item := range cell.Findings {
		switch item.Code {
		case "ZERO_TOOLS_DECLARED", "VISION_CHEAT_DETECTED":
			t.Fatalf("unexpected false positive %s: %+v", item.Code, cell.Findings)
		case "INLINE_SYSTEM_ROLE":
			if item.Severity == severityBug {
				t.Fatalf("429 must not mark INLINE_SYSTEM_ROLE as rejected: %+v", cell.Findings)
			}
		}
	}
	assertHasFinding(t, cell.Findings, "ADDITIONAL_TOOLS_NESTED")
}
