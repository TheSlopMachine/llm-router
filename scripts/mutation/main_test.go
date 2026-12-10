package main

import (
	"reflect"
	"testing"
)

func TestBuildArgumentsDefaults(t *testing.T) {
	for _, key := range []string{
		"MUTATION_PKG", "MUTATION_DIFF", "MUTATION_DRY_RUN", "MUTATION_TEST_SELECTION",
		"MUTATION_THRESHOLD", "MUTATION_STATUSES", "MUTATION_DIFF_STATUSES", "MUTATION_MUTANT", "MUTATION_OUTPUT",
	} {
		t.Setenv(key, "")
	}
	arguments, packages := buildArguments()
	if !reflect.DeepEqual(packages, defaultMutationPackages) {
		t.Fatalf("packages = %v, want %v", packages, defaultMutationPackages)
	}
	want := append([]string{"unleash"}, defaultMutationPackages...)
	if !reflect.DeepEqual(arguments, want) {
		t.Fatalf("arguments = %v, want %v", arguments, want)
	}
}

func TestBuildArgumentsFlagsAndScopedPackages(t *testing.T) {
	t.Setenv("MUTATION_PKG", "./internal/errors ./internal/netguard")
	t.Setenv("MUTATION_DIFF", "HEAD~1")
	t.Setenv("MUTATION_DRY_RUN", "true")
	t.Setenv("MUTATION_TEST_SELECTION", "1")
	t.Setenv("MUTATION_THRESHOLD", "80")
	t.Setenv("MUTATION_STATUSES", "l")
	t.Setenv("MUTATION_DIFF_STATUSES", "l")
	t.Setenv("MUTATION_MUTANT", "deadbeef")
	t.Setenv("MUTATION_OUTPUT", "report.json")

	arguments, packages := buildArguments()
	wantPackages := []string{"./internal/errors", "./internal/netguard"}
	if !reflect.DeepEqual(packages, wantPackages) {
		t.Fatalf("packages = %v, want %v", packages, wantPackages)
	}
	want := []string{
		"unleash",
		"--diff", "HEAD~1",
		"--dry-run",
		"--test-selection",
		"--threshold-efficacy", "80",
		"--output-statuses", "l",
		"--output-diff-statuses", "l",
		"--mutant", "deadbeef",
		"--output", "report.json",
		"./internal/errors", "./internal/netguard",
	}
	if !reflect.DeepEqual(arguments, want) {
		t.Fatalf("arguments = %v, want %v", arguments, want)
	}
}
