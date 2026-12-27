// Command debugmatrix runs isolated throwaway Docker containers pairing CLI
// harnesses against plugins on the running llm-router stack, captures full
// HTTP/SSE wire exchanges and router events, and writes Markdown reports.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

func main() {
	cfg, err := loadConfig()
	if err != nil {
		shared.Failf("%v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	router := newRouterClient(cfg.AdminURL)
	if err := router.checkReady(ctx); err != nil {
		shared.Failf("running router not ready at %s: %v", cfg.AdminURL, err)
	}

	dockerHost, serverInfo, arch, err := resolveDockerHost(ctx, cfg.DockerHost, router)
	if err != nil {
		shared.Failf("%v", err)
	}
	shared.OKf("Docker daemon: %s (%s)", displayDockerHost(dockerHost), serverInfo)

	scriptsDir, err := resolveScriptsDir()
	if err != nil {
		shared.Failf("%v", err)
	}
	docker := &dockerEnvironment{
		Host:       dockerHost,
		ServerInfo: serverInfo,
		Arch:       arch,
		RunID:      cfg.RunID,
		containers: map[string]bool{},
	}
	defer docker.CleanupAll()

	if err := docker.ensureImages(ctx, scriptsDir, cfg.Harnesses, cfg.HarnessVersions, cfg.NoSkip); err != nil {
		shared.Failf("%v", err)
	}

	providers, err := router.listProviders(ctx)
	if err != nil {
		shared.Failf("list providers: %v", err)
	}

	resolvedTargets := make([]resolvedTarget, 0, len(cfg.Plugins))
	for _, target := range cfg.Plugins {
		resolved := router.resolveTarget(ctx, providers, target, cfg.ModelPick)
		resolvedTargets = append(resolvedTargets, resolved)
		switch {
		case resolved.LookupError != "":
			shared.Stepf("%s -> error: %s", target.Raw, resolved.LookupError)
		case resolved.Skipped:
			shared.Stepf("%s -> skipped: %s", target.Raw, resolved.SkipReason)
		default:
			shared.Stepf("%s -> %s", target.Raw, resolved.ModelID)
		}
	}

	resultsByTarget := make([][]cellResult, len(resolvedTargets))
	semaphore := make(chan struct{}, min(cfg.Workers, max(1, len(resolvedTargets))))
	var group sync.WaitGroup

	// Plugins run concurrently; harnesses for the same plugin run sequentially
	// to avoid self-inflicted rate limits and bridge conversation-cap collisions.
	for targetIndex, resolved := range resolvedTargets {
		group.Add(1)
		go func(index int, item resolvedTarget) {
			defer group.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			cells := make([]cellResult, 0, len(cfg.Harnesses))
			for _, harness := range cfg.Harnesses {
				cell := runCell(ctx, cfg, router, docker, item, harness)
				filename, writeErr := writeCellReport(cfg.OutputDirectory, cell)
				if writeErr != nil {
					shared.Failf("write report %s: %v", filename, writeErr)
				}
				shared.Stepf("[%-14s] %-28s x %-8s (%s) -> %s", cell.Verdict, item.Target.Raw, harness, cell.Duration.Round(100*time.Millisecond), filename)
				cells = append(cells, cell)
			}
			resultsByTarget[index] = cells
		}(targetIndex, resolved)
	}
	group.Wait()

	allCells := make([]cellResult, 0, len(resolvedTargets)*len(cfg.Harnesses))
	for _, cells := range resultsByTarget {
		allCells = append(allCells, cells...)
	}

	summaryPath, err := writeSummaryReport(cfg.OutputDirectory, cfg, docker, allCells)
	if err != nil {
		shared.Failf("write summary report: %v", err)
	}
	shared.OKf("Reports written to %s", summaryPath)

	failed := false
	for _, cell := range allCells {
		if cell.Verdict == "FAIL" || cell.Verdict == "INFRA_ERROR" {
			failed = true
			break
		}
	}
	if failed {
		fmt.Fprintln(os.Stderr, "[FAIL] debug-matrix recorded one or more FAIL/INFRA_ERROR cells")
		os.Exit(1)
	}
	shared.OKf("debug-matrix passed")
}
