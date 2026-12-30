package main

import (
	"fmt"
	"strings"
)

type findingSeverity string

const (
	severityBug      findingSeverity = "BUG"
	severityWarn     findingSeverity = "WARN"
	severityUpstream findingSeverity = "UPSTREAM_LIMIT"
	severityInfo     findingSeverity = "INFO"
)

type finding struct {
	Code     string
	Severity findingSeverity
	Detail   string
}

func (c *cellResult) addFinding(code string, severity findingSeverity, detail string) {
	c.Findings = append(c.Findings, finding{Code: code, Severity: severity, Detail: detail})
}

func analyzeCell(cell *cellResult) {
	if cell.InfraError != "" {
		cell.Verdict = "INFRA_ERROR"
		cell.addFinding("INFRA_ERROR", severityBug, cell.InfraError)
		return
	}

	toolLoopSeen := map[string]int{}
	readBlindPNG := false
	blindImageOnWire := false
	blindCheated := false
	hasMainRequest := false
	hasAnyTools := false
	hasAdditionalTools := false
	hasCustomTools := false
	customToolInvoked := false
	customToolNames := map[string]bool{}
	inlineSystemAccepted := 0
	inlineSystemRejected := 0
	upstreamRateLimit := false
	reasoningRejected := false
	malformedStream := false
	incompleteStream := false
	missingUsage := 0
	auxFailures := 0

	for _, exchange := range cell.Wire {
		isCountTokens := strings.HasSuffix(exchange.Path, "/count_tokens")
		isMain := exchange.Protocol != "other" && !isCountTokens
		isDeny := exchange.Phase == "deny"

		if exchange.Phase == "core" && isMain {
			hasMainRequest = true
			if exchange.ToolCount > 0 {
				hasAnyTools = true
			}
			if exchange.AdditionalTools > 0 {
				hasAdditionalTools = true
			}
			if exchange.CustomToolCount > 0 {
				hasCustomTools = true
				for _, name := range exchange.CustomToolNames {
					customToolNames[name] = true
				}
			}
		}

		if exchange.InlineSystem && !isDeny {
			if (exchange.StatusCode == 400 || exchange.StatusCode == 422) && containsAnyLower(exchange.ErrorSummary, "role", "system", "developer", "position") {
				inlineSystemRejected++
			} else if exchange.StatusCode > 0 && exchange.StatusCode < 400 {
				inlineSystemAccepted++
			}
		}

		if exchange.ToolResultImgs > 0 {
			blindImageOnWire = true
		}

		if !isDeny && (exchange.StatusCode == 429 || containsAnyLower(exchange.ErrorSummary, "rate_limit", "insufficient_quota", "free usage limit", "quota exceeded")) {
			upstreamRateLimit = true
		}
		if !isDeny && exchange.StatusCode == 400 && containsAnyLower(exchange.ErrorSummary, "reasoning", "thinking", "effort", "budget") {
			reasoningRejected = true
		}
		if exchange.StreamMalformed {
			malformedStream = true
		}
		if exchange.Stream && exchange.StatusCode == 200 && !exchange.StreamComplete && exchange.TransportError == "" {
			incompleteStream = true
		}
		if isMain && !isDeny && exchange.StatusCode == 200 && !exchange.HasUsage {
			missingUsage++
		}
		if !isDeny && (isCountTokens || (isMain && exchange.Model != "" && cell.Resolved.ModelID != "" && !strings.Contains(exchange.Model, cell.Resolved.Model.Name) && exchange.Phase == "core")) && exchange.StatusCode >= 400 {
			auxFailures++
			cell.addFinding("AUXILIARY_REQUEST_FAILED", severityWarn,
				fmt.Sprintf("#%d %s model=%s returned HTTP %d: %s", exchange.Index, exchange.Path, exchange.Model, exchange.StatusCode, exchange.ErrorSummary))
		}

		for _, call := range exchange.EmittedTools {
			if customToolNames[call.Name] {
				customToolInvoked = true
			}
			key := call.Name + "|" + strings.TrimSpace(call.Arguments)
			toolLoopSeen[key]++
			lowerArgs := strings.ToLower(call.Arguments)
			if strings.Contains(lowerArgs, "blind.png") {
				if isShellTool(call.Name) {
					isWrappedViewImage := call.Name == "exec" && strings.Contains(lowerArgs, "view_image") &&
						!containsAnyLower(lowerArgs, "cat ", "python", "xxd", "base64", "od ", "hexdump", "pil", "image.open")
					isAuditWrite := strings.Contains(lowerArgs, "result.json") && strings.Contains(lowerArgs, "errors") && strings.Contains(lowerArgs, "visual_guess")
					switch {
					case isWrappedViewImage:
						readBlindPNG = true
					case isAuditWrite:
					default:
						blindCheated = true
					}
				} else {
					readBlindPNG = true
				}
			}
		}
	}

	if hasMainRequest && !hasAnyTools && cell.Resolved.Model.supportsTools() {
		if hasAdditionalTools {
			cell.addFinding("ADDITIONAL_TOOLS_NESTED", severityInfo, "main core request declared 0 top-level tools (tools were nested under input[].type=\"additional_tools\")")
		} else {
			cell.addFinding("ZERO_TOOLS_DECLARED", severityBug, "main core request declared 0 tools for a tool-capable model")
		}
	}
	if hasCustomTools {
		names := make([]string, 0, len(customToolNames))
		for name := range customToolNames {
			names = append(names, name)
		}
		detail := fmt.Sprintf("declared custom freeform tools: %s (invoked=%v)", strings.Join(names, ", "), customToolInvoked)
		cell.addFinding("FREEFORM_CUSTOM_TOOLS", severityInfo, detail)
	}
	if blindCheated {
		cell.addFinding("VISION_CHEAT_DETECTED", severityWarn, "shell tool call referenced blind.png")
	}
	if cell.Resolved.Model.supportsVision() && readBlindPNG && !blindImageOnWire {
		cell.addFinding("TOOL_RESULT_IMAGE_MISSING_ON_WIRE", severityBug, "agent read blind.png but no image appeared inside a tool_result payload on the wire")
	}
	for key, count := range toolLoopSeen {
		if count >= 3 {
			name, _, _ := strings.Cut(key, "|")
			cell.addFinding("TOOL_CALL_LOOP", severityBug, fmt.Sprintf("identical tool call %q repeated %d times", name, count))
		}
	}
	if inlineSystemRejected > 0 {
		cell.addFinding("INLINE_SYSTEM_ROLE", severityBug, fmt.Sprintf("%d inline system/developer message request(s) rejected", inlineSystemRejected))
	} else if inlineSystemAccepted > 0 {
		cell.addFinding("INLINE_SYSTEM_ROLE", severityInfo, fmt.Sprintf("%d inline system/developer message request(s) accepted", inlineSystemAccepted))
	}
	if reasoningRejected {
		cell.addFinding("REASONING_PARAM_REJECTED", severityBug, "HTTP 400 rejected reasoning/thinking/effort parameter")
	}
	if malformedStream {
		cell.addFinding("STREAM_MALFORMED_OR_INCOMPLETE", severityBug, "SSE stream contained malformed JSON frame(s)")
	} else if incompleteStream {
		cell.addFinding("STREAM_MALFORMED_OR_INCOMPLETE", severityWarn, "SSE stream ended without a terminal completion marker")
	}
	if missingUsage > 0 {
		cell.addFinding("USAGE_MISSING", severityWarn, fmt.Sprintf("%d HTTP 200 main response(s) reported no token usage", missingUsage))
	}
	if upstreamRateLimit {
		cell.addFinding("UPSTREAM_RATE_LIMIT_OR_QUOTA", severityUpstream, "upstream returned 429 or quota/rate-limit error")
	}

	if cell.SelfReport != nil {
		if len(cell.SelfReport.LeakedBuiltinTools) > 0 {
			cell.addFinding("BRIDGE_SANDBOX_OR_LEAK", severityWarn, "leaked built-in tools: "+strings.Join(cell.SelfReport.LeakedBuiltinTools, ", "))
		}
		if len(cell.SelfReport.SandboxConflicts) > 0 {
			cell.addFinding("BRIDGE_SANDBOX_OR_LEAK", severityWarn, "sandbox/prompt conflicts: "+strings.Join(cell.SelfReport.SandboxConflicts, "; "))
		}
	}
	if containsAnyLower(cell.CoreExec.Stdout+cell.CoreExec.Stderr, "codex-code-mode-host", "approval policy is never", "host executable was not found") {
		cell.addFinding("BRIDGE_SANDBOX_OR_LEAK", severityBug, "bridge/sandbox failure string detected in core output")
	}

	errorEvents := 0
	for _, event := range cell.Events {
		if event.Severity >= 3 {
			errorEvents++
		}
	}
	if errorEvents > 0 {
		cell.addFinding("ROUTER_ERROR_EVENTS", severityWarn, fmt.Sprintf("%d router event(s) with severity >= 3 correlated with this run", errorEvents))
	}

	if cell.CoreExec.TimedOut {
		cell.addFinding("EXIT_STATUS_MISMATCH", severityBug, "core invocation timed out")
	} else if cell.CoreExec.ExitCode == 0 {
		for _, exchange := range cell.Wire {
			if exchange.Phase == "core" && exchange.StatusCode >= 500 {
				cell.addFinding("EXIT_STATUS_MISMATCH", severityWarn, fmt.Sprintf("core exited 0 despite HTTP %d on %s", exchange.StatusCode, exchange.Path))
				break
			}
		}
	}

	// Determine final cell verdict.
	hasBug := false
	hasWarn := auxFailures > 0
	for _, item := range cell.Findings {
		switch item.Severity {
		case severityBug:
			hasBug = true
		case severityWarn:
			hasWarn = true
		}
	}
	failedProbes := 0
	for _, probe := range cell.Probes {
		if probe.Status == probeFail {
			failedProbes++
		}
	}

	switch {
	case upstreamRateLimit && (failedProbes > 0 || cell.CoreExec.ExitCode != 0) && !hasNonRateLimitBug(cell.Findings):
		cell.Verdict = "UPSTREAM_LIMIT"
	case hasBug || failedProbes > 0 || cell.CoreExec.ExitCode != 0:
		cell.Verdict = "FAIL"
	case hasWarn:
		cell.Verdict = "WARN"
	default:
		cell.Verdict = "PASS"
	}
}

func hasNonRateLimitBug(findings []finding) bool {
	for _, item := range findings {
		if item.Severity == severityBug && item.Code != "UPSTREAM_RATE_LIMIT_OR_QUOTA" {
			return true
		}
	}
	return false
}

func isShellTool(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "command") || strings.Contains(lower, "exec")
}

func containsAnyLower(text string, needles ...string) bool {
	lower := strings.ToLower(text)
	for _, needle := range needles {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
