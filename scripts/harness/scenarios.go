package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

var validHarnessScenarios = []string{
	"default",
	"parallel-tools",
	"chained-tools",
	"tool-error",
	"thinking-stream",
	"virtual-failover",
	"retry-429",
	"fatal-error",
	"token-deny",
}

func selectedHarnessScenarios() ([]string, error) {
	raw := strings.ToLower(strings.TrimSpace(shared.Getenv("HARNESS_SCENARIOS", "all")))
	if raw == "" || raw == "all" {
		return append([]string{}, validHarnessScenarios...), nil
	}
	valid := map[string]bool{}
	for _, name := range validHarnessScenarios {
		valid[name] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if !valid[name] {
			return nil, fmt.Errorf("unknown HARNESS_SCENARIOS entry %q (want %s)", name, strings.Join(validHarnessScenarios, ", "))
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func runSingleTurnScenario(driver harnessDriver, runRoot string, target routerTarget, timeout time.Duration, scenario, expectedReply string, expectedFiles map[string]string) error {
	return runLabeledSingleTurnScenario(driver, runRoot, target, timeout, scenario, scenario, expectedReply, expectedFiles)
}

func runLabeledSingleTurnScenario(driver harnessDriver, runRoot string, target routerTarget, timeout time.Duration, label, promptScenario, expectedReply string, expectedFiles map[string]string) error {
	nonce, err := newRunNonce()
	if err != nil {
		return err
	}
	layout, err := newRunLayout(runRoot, driver.name()+"-"+label, nonce)
	if err != nil {
		return err
	}
	extra, err := driver.prepare(layout, target)
	if err != nil {
		return err
	}
	environment := append(baseEnvironment(layout), extra...)
	turn := turnRequest{
		prompt:      scenarioPrompt(1, nonce, promptScenario, "execute "+label),
		sessionID:   driver.newSessionID(),
		routerModel: target.routerModel,
		workdir:     layout.workdir,
	}
	stdout, err := runInvocation(layout, driver.binary(), driver.initialArguments(turn), environment, timeout, 1)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	outcome, err := driver.parseTurn(stdout, turn.sessionID)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if !strings.Contains(outcome.finalText, expectedReply) {
		return fmt.Errorf("%s: reply %q lacks %q", label, outcome.finalText, expectedReply)
	}
	for name, want := range expectedFiles {
		raw, err := os.ReadFile(filepath.Join(layout.workdir, name))
		if err != nil {
			return fmt.Errorf("%s marker file %s: %w", label, name, err)
		}
		if string(raw) != want {
			return fmt.Errorf("%s marker file %s holds %q, want %q", label, name, string(raw), want)
		}
	}
	shared.OKf("%s [%s]: %s", driver.name(), label, expectedReply)
	return nil
}

func runExpectErrorScenario(driver harnessDriver, runRoot string, target routerTarget, timeout time.Duration, scenario string) error {
	nonce, err := newRunNonce()
	if err != nil {
		return err
	}
	layout, err := newRunLayout(runRoot, driver.name()+"-"+scenario, nonce)
	if err != nil {
		return err
	}
	extra, err := driver.prepare(layout, target)
	if err != nil {
		return err
	}
	environment := append(baseEnvironment(layout), extra...)
	turn := turnRequest{
		prompt:      scenarioPrompt(1, nonce, scenario, "execute "+scenario),
		sessionID:   driver.newSessionID(),
		routerModel: target.routerModel,
		workdir:     layout.workdir,
	}
	stdout, err := runInvocation(layout, driver.binary(), driver.initialArguments(turn), environment, timeout, 1)
	if err == nil {
		if _, parseErr := driver.parseTurn(stdout, turn.sessionID); parseErr == nil {
			return fmt.Errorf("%s: expected error/rejection, but harness succeeded", scenario)
		}
	}
	shared.OKf("%s [%s]: rejected cleanly", driver.name(), scenario)
	return nil
}

func runVirtualFailoverScenario(driver harnessDriver, runRoot string, target routerTarget, timeout time.Duration) error {
	vmID, cleanupVM, err := createHarnessVirtualModel(target.adminURL, driver.bareModel(), []string{
		target.limitedModel,
		target.routerModel,
	})
	if err != nil {
		return err
	}
	defer cleanupVM()

	vmTarget := target
	vmTarget.routerModel = "virtual/" + vmID
	return runLabeledSingleTurnScenario(driver, runRoot, vmTarget, timeout, "virtual-failover", "default", phaseReplies[1], map[string]string{
		"phase1.txt": markerFiles["phase1.txt"],
	})
}
