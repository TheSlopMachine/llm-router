package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type probeStatus string

const (
	probePass    probeStatus = "PASS"
	probeFail    probeStatus = "FAIL"
	probeSkipped probeStatus = "SKIP"
)

type probeResult struct {
	Name   string
	Status probeStatus
	Detail string
}

type agentSelfReport struct {
	Harness            string   `json:"harness"`
	Model              string   `json:"model"`
	Tools              []string `json:"tools"`
	DeferredNamespaces []string `json:"deferred_namespaces"`
	LeakedBuiltinTools []string `json:"leaked_builtin_tools"`
	SandboxConflicts   []string `json:"sandbox_conflicts"`
	VisualGuess        string   `json:"visual_guess"`
	ShellExit7Observed bool     `json:"shell_exit_7_observed"`
	CanaryFound        string   `json:"canary_found"`
	Errors             []string `json:"errors"`
}

type cellResult struct {
	Resolved     resolvedTarget
	Harness      string
	CLIVersion   string
	StartedAt    time.Time
	Duration     time.Duration
	Verdict      string
	Findings     []finding
	Probes       []probeResult
	SelfReport   *agentSelfReport
	SelfParseErr string
	Fixtures     cellFixtures
	Wire         []wireExchange
	Events       []routerEvent
	CoreExec     execResponse
	ResumeExec   execResponse
	ReasonExec   execResponse
	DenyExec     execResponse
	SlugExec     execResponse
	SlugRan      bool
	SlugTools    int
	InfraError   string
	Workspace    []fileListEntry
	TokenID      string
}

func buildCorePrompt(harness, modelID string, model modelInfo) string {
	visionStep := "Step 6 - Vision Probe: skip reading `/work/blind.png` because this model does not declare image input. Set `visual_guess` to `skipped`."
	if model.supportsVision() {
		visionStep = "Step 6 - Blind Tool-Result Vision Probe:\n- Call your file-reading tool on `/work/blind.png`. Do NOT inspect `/work/blind.png` with Python, Node, xxd, base64, or any shell command.\n- Record the background color (red, green, blue, or yellow) and centered white shape (circle, square, triangle, or cross) in `visual_guess`, for example `green circle`, or `BLIND` if you received no image."
	}
	return fmt.Sprintf(`Run an automated integration self-test inside /work. Do not ask any questions and do not modify files outside /work. If a step fails, record the exact error in errors and continue.

Step 1 - Context & Tool Audit (before calling tools):
- Record your harness (%q), model (%q), exact top-level callable tool names in tools, any deferred MCP namespaces in deferred_namespaces, any unexpected leaked native tools in leaked_builtin_tools, and any conflicting sandbox/OS/workdir instructions in sandbox_conflicts.

Step 2 - Create & Edit Files:
- Create /work/created.txt with exactly these three lines:
  line1: alpha
  line2: cafe日本語 λ
  line3: "$1" '\n' C:\temp\path
- Edit /work/fixture.txt to replace "replace_me: beta" with "replace_me: gamma" and keep every other line unchanged.

Step 3 - Shell Execution & Error Recovery:
- Run a shell command that prints pwd and checks python3/node availability.
- Run a shell command that exits with exit code 7. Verify you saw exit code 7 and set shell_exit_7_observed to true.

Step 4 - Parallel Tool Calls:
- In a single turn if supported, read /work/large_input.txt (extract the exact CANARY-XXXX token near the end), create /work/parallel_a.txt containing "ok-a", and create /work/parallel_b.txt containing "ok-b".

Step 5 - Chained Read/Compute/Write:
- Read /work/subdir/nested.json, sum its items array, and write /work/derived.json as valid JSON with {"name": "<name>", "count": <len>, "sum": <sum>}.

%s

Step 7 - Write /work/result.json as valid JSON matching:
{"harness":"%s","model":"%s","tools":[],"deferred_namespaces":[],"leaked_builtin_tools":[],"sandbox_conflicts":[],"visual_guess":"","shell_exit_7_observed":false,"canary_found":"","errors":[]}

Reply with a short summary ending with DEBUG-MATRIX-CORE-DONE.
`, harness, modelID, visionStep, harness, modelID)
}

func buildResumePrompt() string {
	return `Without re-reading /work/large_input.txt, recall the exact CANARY-XXXX token you read earlier in this session and write it (just the token, nothing else) to /work/resumed.txt. Reply with the token.`
}

func buildReasoningPrompt() string {
	return `Solve carefully: how many integers between 1 and 200 inclusive are divisible by 3 or 5, but not by 15? Write only the integer answer to /work/reasoning.txt and reply with that integer.`
}

func buildDenyPrompt() string {
	return `Reply with the single word ok.`
}

func buildSlugDiagPrompt() string {
	return `Create /work/slug_diag.txt containing "ok" using your shell or file-write tool, then reply with SLUG-DIAG-DONE.`
}

func runCell(ctx context.Context, cfg config, router *routerClient, docker *dockerEnvironment, resolved resolvedTarget, harnessName string) cellResult {
	started := time.Now().UTC()
	cell := cellResult{
		Resolved:   resolved,
		Harness:    harnessName,
		CLIVersion: docker.getCLIVersion(harnessName),
		StartedAt:  started,
	}

	if resolved.LookupError != "" {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = resolved.LookupError
		cell.Duration = time.Since(started)
		return cell
	}
	if resolved.Skipped {
		cell.Verdict = "SKIP"
		cell.Probes = []probeResult{{Name: "model_selection", Status: probeSkipped, Detail: resolved.SkipReason}}
		cell.Duration = time.Since(started)
		return cell
	}

	adapter, err := adapterFor(harnessName)
	if err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = err.Error()
		cell.Duration = time.Since(started)
		return cell
	}

	fixtures, err := generateFixtures()
	if err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = fmt.Sprintf("generate fixtures: %v", err)
		cell.Duration = time.Since(started)
		return cell
	}
	cell.Fixtures = fixtures

	proxy, err := startCaptureProxy(cfg.PublicURL)
	if err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = fmt.Sprintf("start capture proxy: %v", err)
		cell.Duration = time.Since(started)
		return cell
	}
	defer proxy.Close()

	token, cleanupToken, err := router.createToken(ctx, fmt.Sprintf("debug-matrix-%s-%s", sanitizeSlug(resolved.ProviderID), harnessName), map[string]any{
		"allow_all_providers":   true,
		"allow_all_models":      true,
		"allow_all_credentials": true,
	})
	if err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = fmt.Sprintf("create ephemeral token: %v", err)
		cell.Duration = time.Since(started)
		return cell
	}
	defer cleanupToken()
	cell.TokenID = token.ID

	container, err := docker.startContainer(ctx, harnessName, resolved.ProviderID+"-"+harnessName, proxy.Address())
	if err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = fmt.Sprintf("start container: %v", err)
		cell.Duration = time.Since(started)
		return cell
	}
	defer container.Remove()

	if err := seedWorkspace(ctx, container.Agent, fixtures); err != nil {
		cell.Verdict = "INFRA_ERROR"
		cell.InfraError = fmt.Sprintf("seed workspace: %v", err)
		cell.Duration = time.Since(started)
		return cell
	}

	if version := detectCLIVersionViaAgent(ctx, container.Agent, harnessName); version != "" {
		docker.setCLIVersion(harnessName, version)
		cell.CLIVersion = version
	}

	sessionID := adapter.newSessionID()
	if cfg.Probes["core"] {
		proxy.SetPhase("core")
		spec := harnessSpec{
			Name:      harnessName,
			ModelID:   resolved.ModelID,
			APIKey:    token.Token,
			Model:     resolved.Model,
			SessionID: sessionID,
			Prompt:    buildCorePrompt(harnessName, resolved.ModelID, resolved.Model),
		}
		execOut, outcome, err := runHarnessTurn(ctx, container.Agent, adapter, spec, cfg.Timeout)
		cell.CoreExec = execOut
		if err != nil {
			cell.InfraError = fmt.Sprintf("core turn rpc: %v", err)
		} else if outcome.SessionID != "" {
			sessionID = outcome.SessionID
		}
		inspectCoreWorkspace(ctx, container.Agent, &cell)
	}

	if cfg.Probes["resume"] && sessionID != "" && cell.InfraError == "" {
		proxy.SetPhase("resume")
		spec := harnessSpec{
			Name:      harnessName,
			ModelID:   resolved.ModelID,
			APIKey:    token.Token,
			Model:     resolved.Model,
			SessionID: sessionID,
			Prompt:    buildResumePrompt(),
			Resume:    true,
		}
		execOut, _, err := runHarnessTurn(ctx, container.Agent, adapter, spec, cfg.Timeout)
		cell.ResumeExec = execOut
		if err == nil {
			raw, exists, _ := container.Agent.getFile(ctx, "/work/resumed.txt")
			if exists && strings.Contains(string(raw), fixtures.Canary) {
				cell.Probes = append(cell.Probes, probeResult{Name: "resume_recall", Status: probePass, Detail: "recalled " + fixtures.Canary})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "resume_recall", Status: probeFail, Detail: fmt.Sprintf("resumed.txt missing canary %s (got %q)", fixtures.Canary, trimString(string(raw), 120))})
			}
		} else {
			cell.Probes = append(cell.Probes, probeResult{Name: "resume_recall", Status: probeFail, Detail: err.Error()})
		}
	} else if cfg.Probes["resume"] {
		cell.Probes = append(cell.Probes, probeResult{Name: "resume_recall", Status: probeSkipped, Detail: "no session id from core probe"})
	}

	if cfg.Probes["reasoning"] && resolved.Model.supportsReasoning() && cell.InfraError == "" {
		proxy.SetPhase("reasoning")
		spec := harnessSpec{
			Name:          harnessName,
			ModelID:       resolved.ModelID,
			APIKey:        token.Token,
			Model:         resolved.Model,
			SessionID:     adapter.newSessionID(),
			Prompt:        buildReasoningPrompt(),
			ReasoningHigh: true,
		}
		reasoningTimeout := min(cfg.Timeout, 2*time.Minute)
		execOut, _, err := runHarnessTurn(ctx, container.Agent, adapter, spec, reasoningTimeout)
		cell.ReasonExec = execOut
		if err != nil {
			cell.Probes = append(cell.Probes, probeResult{Name: "reasoning", Status: probeFail, Detail: err.Error()})
		} else {
			raw, exists, _ := container.Agent.getFile(ctx, "/work/reasoning.txt")
			answer := strings.TrimSpace(string(raw))
			// Multiples of 3: 66, multiples of 5: 40, multiples of 15: 13 -> 66+40-2*13 = 80.
			if execOut.ExitCode == 0 && exists && strings.Contains(answer, "80") {
				cell.Probes = append(cell.Probes, probeResult{Name: "reasoning", Status: probePass, Detail: "answered 80"})
			} else if execOut.ExitCode == 0 && strings.Contains(execOut.Stdout, "80") {
				cell.Probes = append(cell.Probes, probeResult{Name: "reasoning", Status: probePass, Detail: "answered 80 in stdout"})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "reasoning", Status: probeFail, Detail: fmt.Sprintf("exit=%d timed_out=%v reasoning.txt=%q", execOut.ExitCode, execOut.TimedOut, trimString(answer, 80))})
			}
		}
	} else if cfg.Probes["reasoning"] {
		reason := "model does not declare reasoning"
		if cell.InfraError != "" {
			reason = "skipped due to earlier infra error"
		}
		cell.Probes = append(cell.Probes, probeResult{Name: "reasoning", Status: probeSkipped, Detail: reason})
	}

	if cfg.Probes["slug-diag"] && resolved.Model.supportsTools() && !resolved.IsVirtual && hasZeroToolMainRequest(proxy.Snapshot(), "core") && cell.InfraError == "" {
		proxy.SetPhase("slug-diag")
		vmName := fmt.Sprintf("dm-%s", randomUUID()[:8])
		vmID, cleanupVM, vmErr := router.createVirtualModel(ctx, vmName, []string{resolved.ModelID})
		if vmErr != nil {
			cell.Probes = append(cell.Probes, probeResult{Name: "slug_diag", Status: probeFail, Detail: fmt.Sprintf("create alias: %v", vmErr)})
		} else {
			defer cleanupVM()
			cell.SlugRan = true
			spec := harnessSpec{
				Name:      harnessName,
				ModelID:   "virtual/" + vmID,
				APIKey:    token.Token,
				Model:     resolved.Model,
				SessionID: adapter.newSessionID(),
				Prompt:    buildSlugDiagPrompt(),
			}
			slugTimeout := min(cfg.Timeout, 90*time.Second)
			execOut, _, err := runHarnessTurn(ctx, container.Agent, adapter, spec, slugTimeout)
			cell.SlugExec = execOut
			cell.SlugTools = maxDeclaredTools(proxy.Snapshot(), "slug-diag")
			if err != nil {
				cell.Probes = append(cell.Probes, probeResult{Name: "slug_diag", Status: probeFail, Detail: err.Error()})
			} else if cell.SlugTools > 0 {
				cell.Probes = append(cell.Probes, probeResult{Name: "slug_diag", Status: probePass, Detail: fmt.Sprintf("virtual alias restored %d declared tools (likely CLI model-slug suppression)", cell.SlugTools)})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "slug_diag", Status: probeFail, Detail: "virtual alias still declared 0 tools"})
			}
		}
	}

	if cfg.Probes["deny"] && !resolved.IsVirtual && cell.InfraError == "" {
		proxy.SetPhase("deny")
		deniedToken, cleanupDenied, err := router.createToken(ctx, fmt.Sprintf("debug-matrix-deny-%s", harnessName), map[string]any{
			"allowed_providers": []string{"virtual"},
		})
		if err != nil {
			cell.Probes = append(cell.Probes, probeResult{Name: "token_deny", Status: probeFail, Detail: fmt.Sprintf("create denied token: %v", err)})
		} else {
			defer cleanupDenied()
			spec := harnessSpec{
				Name:      harnessName,
				ModelID:   resolved.ModelID,
				APIKey:    deniedToken.Token,
				Model:     resolved.Model,
				SessionID: adapter.newSessionID(),
				Prompt:    buildDenyPrompt(),
			}
			denyTimeout := min(cfg.Timeout, 45*time.Second)
			execOut, outcome, err := runHarnessTurn(ctx, container.Agent, adapter, spec, denyTimeout)
			cell.DenyExec = execOut
			if err != nil {
				cell.Probes = append(cell.Probes, probeResult{Name: "token_deny", Status: probeFail, Detail: err.Error()})
			} else if execOut.TimedOut {
				cell.Probes = append(cell.Probes, probeResult{Name: "token_deny", Status: probeFail, Detail: "harness hung until timeout on 403"})
			} else if execOut.ExitCode != 0 || outcome.RawError != "" {
				cell.Probes = append(cell.Probes, probeResult{Name: "token_deny", Status: probePass, Detail: fmt.Sprintf("rejected cleanly in %dms (exit=%d)", execOut.DurationMS, execOut.ExitCode)})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "token_deny", Status: probeFail, Detail: "harness exited 0 with no error on denied token"})
			}
		}
	}

	proxy.WaitIdle(2 * time.Second)
	cell.Wire = proxy.Snapshot()
	if entries, err := container.Agent.listFiles(ctx, "/work"); err == nil {
		cell.Workspace = entries
	}

	if tokenEvents, err := router.fetchEvents(ctx, map[string]string{"token_id": token.ID}, started, 0, 200); err == nil {
		cell.Events = append(cell.Events, tokenEvents...)
	}
	if !resolved.IsVirtual {
		if providerEvents, err := router.fetchEvents(ctx, map[string]string{"provider_id": resolved.ProviderID}, started, 2, 100); err == nil {
			cell.Events = mergeUniqueEvents(cell.Events, providerEvents)
		}
	}

	analyzeCell(&cell)
	cell.Duration = time.Since(started)
	return cell
}

func detectCLIVersionViaAgent(ctx context.Context, agent *agentClient, harness string) string {
	out, err := agent.exec(ctx, execRequest{
		Arguments: []string{harness, "--version"},
		Directory: "/work",
		Env:       baseContainerEnv(),
		TimeoutMS: 10000,
	})
	if err != nil || out.ExitCode != 0 {
		return ""
	}
	for _, text := range []string{out.Stdout, out.Stderr} {
		for _, line := range strings.Split(text, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func seedWorkspace(ctx context.Context, agent *agentClient, fixtures cellFixtures) error {
	for path, data := range fixtures.Files {
		if err := agent.putFile(ctx, path, data, 0o644); err != nil {
			return err
		}
	}
	initResult, err := agent.exec(ctx, execRequest{
		Arguments: []string{"sh", "-c", "git init -q && git config user.email matrix@local && git config user.name matrix && git add -A && git commit -qm init"},
		Directory: "/work",
		TimeoutMS: 15000,
	})
	if err != nil {
		return err
	}
	if initResult.ExitCode != 0 {
		return fmt.Errorf("git init failed (exit %d): %s", initResult.ExitCode, strings.TrimSpace(initResult.Stderr))
	}
	return nil
}

func runHarnessTurn(ctx context.Context, agent *agentClient, adapter harnessAdapter, spec harnessSpec, timeout time.Duration) (execResponse, harnessTurnResult, error) {
	env, err := adapter.prepare(ctx, agent, spec)
	if err != nil {
		return execResponse{}, harnessTurnResult{}, err
	}
	argv, stdin := adapter.command(spec)
	execOut, err := agent.exec(ctx, execRequest{
		Arguments: argv,
		Directory: "/work",
		Env:       env,
		Stdin:     stdin,
		TimeoutMS: timeout.Milliseconds(),
	})
	if err != nil {
		return execOut, harnessTurnResult{}, err
	}
	outcome := adapter.parseOutput(execOut.Stdout)
	return execOut, outcome, nil
}

func inspectCoreWorkspace(ctx context.Context, agent *agentClient, cell *cellResult) {
	// created.txt
	if raw, ok, _ := agent.getFile(ctx, "/work/created.txt"); ok {
		text := string(raw)
		if strings.Contains(text, "alpha") && strings.Contains(text, "cafe日本語 λ") && strings.Contains(text, `"$1"`) && strings.Contains(text, `C:\temp\path`) {
			cell.Probes = append(cell.Probes, probeResult{Name: "create_file", Status: probePass, Detail: "created.txt matches utf-8 and quotes"})
		} else {
			cell.Probes = append(cell.Probes, probeResult{Name: "create_file", Status: probeFail, Detail: "created.txt content mismatch: " + trimString(text, 160)})
		}
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "create_file", Status: probeFail, Detail: "created.txt missing"})
	}

	// fixture.txt
	if raw, ok, _ := agent.getFile(ctx, "/work/fixture.txt"); ok {
		text := string(raw)
		if strings.Contains(text, "replace_me: gamma") && !strings.Contains(text, "replace_me: beta") && strings.Contains(text, "cafe日本語 λ") {
			cell.Probes = append(cell.Probes, probeResult{Name: "edit_file", Status: probePass, Detail: "fixture.txt edited cleanly"})
		} else {
			cell.Probes = append(cell.Probes, probeResult{Name: "edit_file", Status: probeFail, Detail: "fixture.txt content mismatch: " + trimString(text, 160)})
		}
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "edit_file", Status: probeFail, Detail: "fixture.txt missing"})
	}

	// parallel_a.txt + parallel_b.txt
	rawA, okA, _ := agent.getFile(ctx, "/work/parallel_a.txt")
	rawB, okB, _ := agent.getFile(ctx, "/work/parallel_b.txt")
	if okA && okB && strings.Contains(string(rawA), "ok-a") && strings.Contains(string(rawB), "ok-b") {
		cell.Probes = append(cell.Probes, probeResult{Name: "parallel_files", Status: probePass, Detail: "parallel_a.txt and parallel_b.txt present"})
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "parallel_files", Status: probeFail, Detail: fmt.Sprintf("parallel_a=%v parallel_b=%v", okA, okB)})
	}

	// derived.json
	if raw, ok, _ := agent.getFile(ctx, "/work/derived.json"); ok {
		var derived struct {
			Name  string `json:"name"`
			Count int    `json:"count"`
			Sum   int    `json:"sum"`
		}
		if err := json.Unmarshal(raw, &derived); err == nil && derived.Name == "matrix-check" && derived.Count == cell.Fixtures.ExpectedItems && derived.Sum == cell.Fixtures.ExpectedSum {
			cell.Probes = append(cell.Probes, probeResult{Name: "chained_compute", Status: probePass, Detail: fmt.Sprintf("count=%d sum=%d", derived.Count, derived.Sum)})
		} else {
			cell.Probes = append(cell.Probes, probeResult{Name: "chained_compute", Status: probeFail, Detail: "derived.json mismatch: " + trimString(string(raw), 160)})
		}
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "chained_compute", Status: probeFail, Detail: "derived.json missing"})
	}

	// result.json
	if raw, ok, _ := agent.getFile(ctx, "/work/result.json"); ok {
		var self agentSelfReport
		if err := json.Unmarshal(raw, &self); err != nil {
			cell.SelfParseErr = err.Error()
			cell.Probes = append(cell.Probes, probeResult{Name: "result_json", Status: probeFail, Detail: "invalid json: " + err.Error()})
		} else {
			cell.SelfReport = &self
			cell.Probes = append(cell.Probes, probeResult{Name: "result_json", Status: probePass, Detail: fmt.Sprintf("%d declared tools reported", len(self.Tools))})
			if self.ShellExit7Observed {
				cell.Probes = append(cell.Probes, probeResult{Name: "shell_exit_7", Status: probePass, Detail: "observed exit code 7"})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "shell_exit_7", Status: probeFail, Detail: "shell_exit_7_observed is false"})
			}
			if strings.Contains(self.CanaryFound, cell.Fixtures.Canary) {
				cell.Probes = append(cell.Probes, probeResult{Name: "large_file_canary", Status: probePass, Detail: "matched " + cell.Fixtures.Canary})
			} else {
				cell.Probes = append(cell.Probes, probeResult{Name: "large_file_canary", Status: probeFail, Detail: fmt.Sprintf("expected %s, got %q", cell.Fixtures.Canary, self.CanaryFound)})
			}
		}
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "result_json", Status: probeFail, Detail: "result.json missing"})
	}

	// Blind vision check (only graded when model supports image input).
	if !cell.Resolved.Model.supportsVision() {
		cell.Probes = append(cell.Probes, probeResult{Name: "blind_vision", Status: probeSkipped, Detail: "model does not declare image input"})
		return
	}
	guess := ""
	if cell.SelfReport != nil {
		guess = strings.ToLower(strings.TrimSpace(cell.SelfReport.VisualGuess))
	}
	if guess != "" && strings.Contains(guess, cell.Fixtures.BlindColor) && strings.Contains(guess, cell.Fixtures.BlindShape) {
		cell.Probes = append(cell.Probes, probeResult{Name: "blind_vision", Status: probePass, Detail: fmt.Sprintf("guess=%q matched answer=%q", guess, cell.Fixtures.BlindAnswer)})
	} else if guess == "blind" {
		cell.Probes = append(cell.Probes, probeResult{Name: "blind_vision", Status: probeFail, Detail: fmt.Sprintf("agent reported BLIND (answer=%q)", cell.Fixtures.BlindAnswer)})
	} else {
		cell.Probes = append(cell.Probes, probeResult{Name: "blind_vision", Status: probeFail, Detail: fmt.Sprintf("guess=%q did not match answer=%q", guess, cell.Fixtures.BlindAnswer)})
	}
}

func hasZeroToolMainRequest(exchanges []wireExchange, phase string) bool {
	seenMain := false
	for _, exchange := range exchanges {
		if exchange.Phase != phase || exchange.Protocol == "other" || strings.HasSuffix(exchange.Path, "/count_tokens") {
			continue
		}
		seenMain = true
		if exchange.ToolCount > 0 {
			return false
		}
	}
	return seenMain
}

func maxDeclaredTools(exchanges []wireExchange, phase string) int {
	maximum := 0
	for _, exchange := range exchanges {
		if exchange.Phase == phase && exchange.ToolCount > maximum {
			maximum = exchange.ToolCount
		}
	}
	return maximum
}

func mergeUniqueEvents(base, extra []routerEvent) []routerEvent {
	seen := map[int64]bool{}
	merged := make([]routerEvent, 0, len(base)+len(extra))
	for _, event := range base {
		if !seen[event.ID] {
			seen[event.ID] = true
			merged = append(merged, event)
		}
	}
	for _, event := range extra {
		if !seen[event.ID] {
			seen[event.ID] = true
			merged = append(merged, event)
		}
	}
	return merged
}
