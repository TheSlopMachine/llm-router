package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func cellReportFilename(cell cellResult) string {
	return fmt.Sprintf("%s--%s.md", sanitizeSlug(cell.Resolved.Target.Raw), sanitizeSlug(cell.Harness))
}

func writeCellReport(outputDir string, cell cellResult) (string, error) {
	filename := cellReportFilename(cell)
	fullPath := filepath.Join(outputDir, filename)
	if err := os.WriteFile(fullPath, []byte(renderCellReport(cell)), 0o644); err != nil {
		return "", err
	}
	return filename, nil
}

func writeSummaryReport(outputDir string, cfg config, docker *dockerEnvironment, cells []cellResult) (string, error) {
	fullPath := filepath.Join(outputDir, "summary.md")
	if err := os.WriteFile(fullPath, []byte(renderSummaryReport(cfg, docker, cells)), 0o644); err != nil {
		return "", err
	}
	return fullPath, nil
}

func renderSummaryReport(cfg config, docker *dockerEnvironment, cells []cellResult) string {
	var out strings.Builder
	out.WriteString("# Debug Matrix Summary\n\n")
	fmt.Fprintf(&out, "- Run ID: `%s`\n", cfg.RunID)
	fmt.Fprintf(&out, "- Router URL: `%s`\n", cfg.PublicURL)
	fmt.Fprintf(&out, "- Admin URL: `%s`\n", cfg.AdminURL)
	fmt.Fprintf(&out, "- Docker daemon: `%s` (%s)\n", displayDockerHost(docker.Host), docker.ServerInfo)
	fmt.Fprintf(&out, "- Model pick: `%s`\n", cfg.ModelPick)
	out.WriteString("- Harness CLI versions:\n")
	for _, harness := range cfg.Harnesses {
		fmt.Fprintf(&out, "  - `%s`: `%s`\n", harness, docker.getCLIVersion(harness))
	}
	out.WriteString("\n## Verdict Matrix\n\n")

	out.WriteString("| Target | Model |")
	for _, harness := range cfg.Harnesses {
		fmt.Fprintf(&out, " %s |", harness)
	}
	out.WriteString("\n|---|---|")
	for range cfg.Harnesses {
		out.WriteString("---|")
	}
	out.WriteString("\n")

	lookup := map[string]cellResult{}
	modelByTarget := map[string]string{}
	for _, cell := range cells {
		lookup[cell.Resolved.Target.Raw+"|"+cell.Harness] = cell
		if cell.Resolved.ModelID != "" {
			modelByTarget[cell.Resolved.Target.Raw] = cell.Resolved.ModelID
		}
	}

	for _, target := range cfg.Plugins {
		modelLabel := modelByTarget[target.Raw]
		if modelLabel == "" {
			modelLabel = "-"
		}
		fmt.Fprintf(&out, "| `%s` | `%s` |", target.Raw, modelLabel)
		for _, harness := range cfg.Harnesses {
			cell, ok := lookup[target.Raw+"|"+harness]
			if !ok {
				out.WriteString(" - |")
				continue
			}
			file := cellReportFilename(cell)
			fmt.Fprintf(&out, " [%s](%s) (%s) |", cell.Verdict, file, cell.Duration.Round(time.Second))
		}
		out.WriteString("\n")
	}

	counts := map[string]int{}
	findingCounts := map[string]int{}
	for _, cell := range cells {
		counts[cell.Verdict]++
		for _, item := range cell.Findings {
			findingCounts[item.Code]++
		}
	}
	out.WriteString("\n## Totals\n\n")
	for _, verdict := range []string{"PASS", "WARN", "UPSTREAM_LIMIT", "FAIL", "SKIP", "INFRA_ERROR"} {
		if counts[verdict] > 0 {
			fmt.Fprintf(&out, "- %s: %d\n", verdict, counts[verdict])
		}
	}

	if len(findingCounts) > 0 {
		out.WriteString("\n## Findings\n\n")
		codes := make([]string, 0, len(findingCounts))
		for code := range findingCounts {
			codes = append(codes, code)
		}
		sort.Strings(codes)
		for _, code := range codes {
			fmt.Fprintf(&out, "- `%s`: %d\n", code, findingCounts[code])
		}
	}
	return out.String()
}

func renderCellReport(cell cellResult) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# %s x %s\n\n", cell.Resolved.Target.Raw, cell.Harness)
	fmt.Fprintf(&out, "- Verdict: **%s**\n", cell.Verdict)
	fmt.Fprintf(&out, "- Started: `%s`\n", cell.StartedAt.Format(time.RFC3339))
	fmt.Fprintf(&out, "- Duration: `%s`\n", cell.Duration.Round(100*time.Millisecond))
	fmt.Fprintf(&out, "- Harness CLI: `%s` (`%s`)\n", cell.Harness, cell.CLIVersion)
	fmt.Fprintf(&out, "- Provider: `%s` (type `%s`)\n", cell.Resolved.ProviderID, cell.Resolved.TypeKey)
	fmt.Fprintf(&out, "- Model: `%s`\n", cell.Resolved.ModelID)
	if len(cell.Resolved.Model.Capabilities) > 0 {
		fmt.Fprintf(&out, "- Capabilities: `%s`\n", strings.Join(cell.Resolved.Model.Capabilities, ", "))
	}
	if len(cell.Resolved.Model.InputModalities) > 0 {
		fmt.Fprintf(&out, "- Input modalities: `%s`\n", strings.Join(cell.Resolved.Model.InputModalities, ", "))
	}
	if cell.Resolved.Model.Reasoning != nil {
		fmt.Fprintf(&out, "- Reasoning: efforts=`%v` max_budget_tokens=`%d`\n",
			cell.Resolved.Model.Reasoning.SupportedEfforts, cell.Resolved.Model.Reasoning.MaxBudgetTokens)
	}
	if cell.Resolved.Model.ContextWindow > 0 {
		fmt.Fprintf(&out, "- Context window: `%d` (rank `%d`)\n", cell.Resolved.Model.ContextWindow, cell.Resolved.Model.Rank)
	}

	out.WriteString("\n## Automated Findings\n\n")
	if len(cell.Findings) == 0 {
		out.WriteString("None.\n")
	} else {
		for _, item := range cell.Findings {
			fmt.Fprintf(&out, "- [%s] `%s`: %s\n", item.Severity, item.Code, item.Detail)
		}
	}

	out.WriteString("\n## Probes\n\n")
	if len(cell.Probes) == 0 {
		out.WriteString("No probes ran.\n")
	} else {
		out.WriteString("| Probe | Status | Detail |\n|---|---|---|\n")
		for _, probe := range cell.Probes {
			fmt.Fprintf(&out, "| `%s` | %s | %s |\n", probe.Name, probe.Status, escapeCell(probe.Detail))
		}
	}

	out.WriteString("\n## Tool-Surface Audit\n\n")
	if cell.SelfReport != nil {
		fmt.Fprintf(&out, "- Reported tools (%d): `%s`\n", len(cell.SelfReport.Tools), strings.Join(cell.SelfReport.Tools, ", "))
		fmt.Fprintf(&out, "- Deferred namespaces: `%s`\n", joinOrNone(cell.SelfReport.DeferredNamespaces))
		fmt.Fprintf(&out, "- Leaked built-in tools: `%s`\n", joinOrNone(cell.SelfReport.LeakedBuiltinTools))
		fmt.Fprintf(&out, "- Sandbox conflicts: `%s`\n", joinOrNone(cell.SelfReport.SandboxConflicts))
		fmt.Fprintf(&out, "- Visual guess: `%s` (answer: `%s`)\n", cell.SelfReport.VisualGuess, cell.Fixtures.BlindAnswer)
		if len(cell.SelfReport.Errors) > 0 {
			fmt.Fprintf(&out, "- Self-reported errors: `%s`\n", strings.Join(cell.SelfReport.Errors, " | "))
		}
	} else if cell.SelfParseErr != "" {
		fmt.Fprintf(&out, "result.json parse error: `%s`\n", cell.SelfParseErr)
	} else {
		out.WriteString("No result.json reported.\n")
	}

	out.WriteString("\n## Wire Trace\n\n")
	if len(cell.Wire) == 0 {
		out.WriteString("No HTTP requests captured.\n")
	} else {
		out.WriteString("| # | Phase | Method & Path | Model | Stream | Tools | Msgs | Img (U/T) | Reasoning | Status | TTFB | Total | Finish | Emitted Tools | Usage (I/O) | Error |\n")
		out.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		for _, ex := range cell.Wire {
			emitted := make([]string, 0, len(ex.EmittedTools))
			for _, tc := range ex.EmittedTools {
				emitted = append(emitted, tc.Name)
			}
			toolsLabel := fmt.Sprintf("%d", ex.ToolCount)
			if ex.CustomToolCount > 0 {
				toolsLabel = fmt.Sprintf("%d (%d custom)", ex.ToolCount, ex.CustomToolCount)
			}
			usage := "-"
			if ex.HasUsage {
				usage = fmt.Sprintf("%d/%d", ex.InputTokens, ex.OutputTokens)
			}
			fmt.Fprintf(&out, "| %d | %s | `%s %s` | `%s` | %v | %s | %d | %d/%d | `%s` | %d | %dms | %dms | `%s` | `%s` | %s | %s |\n",
				ex.Index,
				ex.Phase,
				ex.Method,
				ex.Path,
				ex.Model,
				ex.Stream,
				toolsLabel,
				ex.MessageCount,
				ex.UserImages,
				ex.ToolResultImgs,
				escapeCell(ex.ReasoningSummary),
				ex.StatusCode,
				ex.TTFBMS,
				ex.DurationMS,
				ex.FinishReason,
				escapeCell(strings.Join(emitted, ", ")),
				usage,
				escapeCell(ex.ErrorSummary),
			)
		}
	}

	out.WriteString("\n## Router Events\n\n")
	if len(cell.Events) == 0 {
		out.WriteString("None correlated.\n")
	} else {
		out.WriteString("| ID | Time | Severity | Message | Keys |\n|---|---|---|---|---|\n")
		limit := min(len(cell.Events), 60)
		for _, event := range cell.Events[:limit] {
			keys := event.keyMap()
			keyNames := make([]string, 0, len(keys))
			for key := range keys {
				keyNames = append(keyNames, key)
			}
			sort.Strings(keyNames)
			pairs := make([]string, 0, len(keyNames))
			for _, key := range keyNames {
				pairs = append(pairs, key+"="+trimString(keys[key], 80))
			}
			fmt.Fprintf(&out, "| %d | %s | %d | %s | %s |\n",
				event.ID, event.Timestamp, event.Severity, escapeCell(event.Message), escapeCell(strings.Join(pairs, " ")))
		}
	}

	if cell.Verdict != "PASS" {
		out.WriteString("\n## Failure Diagnostics\n\n")
		for _, ex := range cell.Wire {
			if ex.StatusCode >= 400 || ex.StreamMalformed {
				fmt.Fprintf(&out, "### Failing Exchange #%d (`%s %s`, HTTP %d)\n\n", ex.Index, ex.Method, ex.Path, ex.StatusCode)
				out.WriteString("Request excerpt:\n```json\n" + ex.RequestExcerpt + "\n```\n\n")
				out.WriteString("Response excerpt:\n```\n" + ex.ResponseExcerpt + "\n```\n\n")
				break
			}
		}
		if cell.CoreExec.Stdout != "" || cell.CoreExec.Stderr != "" {
			fmt.Fprintf(&out, "### Core CLI Output (exit=%d, timed_out=%v)\n\n", cell.CoreExec.ExitCode, cell.CoreExec.TimedOut)
			if cell.CoreExec.Stderr != "" {
				out.WriteString("stderr tail:\n```\n" + tailLines(cell.CoreExec.Stderr, 40) + "\n```\n\n")
			}
			if cell.CoreExec.Stdout != "" {
				out.WriteString("stdout tail:\n```\n" + tailLines(cell.CoreExec.Stdout, 40) + "\n```\n\n")
			}
		}
	}

	return out.String()
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

func escapeCell(text string) string {
	text = strings.ReplaceAll(text, "|", "\\|")
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", "")
	return text
}
