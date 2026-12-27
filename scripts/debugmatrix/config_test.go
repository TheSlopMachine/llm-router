package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPrepareOutputDirectoryLeafOnly(t *testing.T) {
	base := t.TempDir()

	// Missing parent must fail.
	missingParent := filepath.Join(base, "no-such-parent", "leaf")
	if _, err := prepareOutputDirectory(missingParent); err == nil {
		t.Fatalf("expected error when parent directory does not exist")
	}

	// Existing parent with missing leaf must create only the leaf.
	leaf := filepath.Join(base, "reports")
	got, err := prepareOutputDirectory(leaf)
	if err != nil {
		t.Fatalf("prepareOutputDirectory(%q): %v", leaf, err)
	}
	if got != filepath.Clean(leaf) {
		t.Fatalf("got %q, want %q", got, filepath.Clean(leaf))
	}
	info, err := os.Stat(got)
	if err != nil || !info.IsDir() {
		t.Fatalf("leaf directory was not created: %v", err)
	}

	// Calling again on an existing directory succeeds.
	if _, err := prepareOutputDirectory(leaf); err != nil {
		t.Fatalf("expected existing directory to succeed: %v", err)
	}

	// Regular file must fail.
	filePath := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareOutputDirectory(filePath); err == nil {
		t.Fatalf("expected error when OUTPUT is a regular file")
	}
}

func TestParseTargetsAndHarnessesAndVersions(t *testing.T) {
	targets, err := parsePluginTargets("google, kiro codex/gpt-6-luna groq/openai/gpt-oss-120b google")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 4 {
		t.Fatalf("got %d targets, want 4: %+v", len(targets), targets)
	}
	if targets[2].Provider != "codex" || targets[2].Model != "gpt-6-luna" {
		t.Fatalf("unexpected explicit target: %+v", targets[2])
	}
	if targets[3].Provider != "groq" || targets[3].Model != "openai/gpt-oss-120b" {
		t.Fatalf("unexpected nested model target: %+v", targets[3])
	}
	if _, err := parsePluginTargets("google/"); err == nil {
		t.Fatalf("expected error on trailing slash")
	}

	harnesses, err := parseHarnesses("antigravity, claude")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(harnesses, []string{"agy", "claude"}) {
		t.Fatalf("got harnesses %v", harnesses)
	}
	all, err := parseHarnesses("")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(all, allHarnesses) {
		t.Fatalf("got default harnesses %v, want %v", all, allHarnesses)
	}
	if _, err := parseHarnesses("unknown"); err == nil {
		t.Fatalf("expected error on unknown harness")
	}

	if err := validateVersions(map[string]string{"claude": "2.1.296", "codex": "latest"}); err != nil {
		t.Fatalf("unexpected version error: %v", err)
	}
	if err := validateVersions(map[string]string{"claude": "bad;rm -rf /"}); err == nil {
		t.Fatalf("expected error on unsafe version string")
	}
}
