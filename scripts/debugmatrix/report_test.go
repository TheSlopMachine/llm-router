package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReportRendering(t *testing.T) {
	dir := t.TempDir()
	cfg := config{
		RunID:           "20261227-120000",
		PublicURL:       "http://127.0.0.1:38081",
		AdminURL:        "http://127.0.0.1:38082",
		ModelPick:       "best",
		Plugins:         []pluginTarget{{Raw: "google", Provider: "google"}},
		Harnesses:       []string{"claude"},
		OutputDirectory: dir,
	}
	docker := &dockerEnvironment{
		Host:        "tcp://127.0.0.1:2375",
		ServerInfo:  "Linux | linux | amd64",
		CLIVersions: map[string]string{"claude": "2.1.296"},
	}
	cell := cellResult{
		Resolved: resolvedTarget{
			Target:     cfg.Plugins[0],
			ProviderID: "google",
			TypeKey:    "google",
			ModelID:    "google/gemini-2.5-flash",
		},
		Harness:    "claude",
		CLIVersion: "2.1.296",
		StartedAt:  time.Now().UTC(),
		Duration:   12 * time.Second,
		Verdict:    "PASS",
		Probes:     []probeResult{{Name: "create_file", Status: probePass, Detail: "ok"}},
	}

	filename, err := writeCellReport(dir, cell)
	if err != nil {
		t.Fatal(err)
	}
	if filename != "google--claude.md" {
		t.Fatalf("unexpected filename %q", filename)
	}
	summaryPath, err := writeSummaryReport(dir, cfg, docker, []cellResult{cell})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "[PASS](google--claude.md)") {
		t.Fatalf("summary missing cell link:\n%s", string(raw))
	}
	if _, err := os.Stat(filepath.Join(dir, filename)); err != nil {
		t.Fatalf("cell report missing: %v", err)
	}
}
