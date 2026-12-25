package main

import (
	"os"
	"path/filepath"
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

func TestFilterDiffFilesToPackages_SkipsNonMutatableFiles(t *testing.T) {
	files := []string{
		"internal/errors/errors_test.go",
		"scripts/e2e/main.go",
		"internal/testutil/testutil.go",
		"internal/db/record/models.go",
		"cmd/llm-router/main.go",
		"internal/i18n/messages_en.go",
	}
	if got := filterDiffFilesToPackages(files, nil); len(got) != 0 {
		t.Fatalf("expected empty package list, got %v", got)
	}
}

func TestFilterDiffFilesToPackages_SelectsChangedRootPackages(t *testing.T) {
	files := []string{
		"internal/services/admin/gorm_service.go",
		"internal/services/admin/gorm_service_test.go",
		"scripts/e2e/main.go",
		"internal/errors/errors.go",
	}
	got := filterDiffFilesToPackages(files, nil)
	want := []string{"./internal/errors", "./internal/services/admin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("packages = %v, want %v", got, want)
	}
}

func TestShardPackagesDealsRoundRobin(t *testing.T) {
	packages := []string{"./a", "./b", "./c", "./d", "./e"}
	got := shardPackages(packages, 2)
	want := []string{"./a ./c ./e", "./b ./d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shards = %v, want %v", got, want)
	}
}

func TestShardPackagesNeverMakesEmptyShards(t *testing.T) {
	got := shardPackages([]string{"./a", "./b"}, 8)
	want := []string{"./a", "./b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shards = %v, want %v", got, want)
	}
	if empty := shardPackages(nil, 8); empty == nil || len(empty) != 0 {
		t.Fatalf("no packages gave %#v, want an empty non-nil list that encodes as []", empty)
	}
}

func TestFilterDiffFilesToPackages_IntersectsExplicitPackages(t *testing.T) {
	files := []string{
		"internal/services/admin/gorm_service.go",
	}
	if got := filterDiffFilesToPackages(files, []string{"./internal/errors"}); len(got) != 0 {
		t.Fatalf("expected empty intersection, got %v", got)
	}
	got := filterDiffFilesToPackages(files, []string{"./internal/services/..."})
	want := []string{"./internal/services/admin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("packages = %v, want %v", got, want)
	}
}

func TestBalanceShardsIsolatesLargestPackage(t *testing.T) {
	packages := []string{"./a", "./b", "./c", "./d"}
	weights := map[string]int{"./a": 100, "./b": 10, "./c": 10, "./d": 10}
	got := balanceShards(packages, weights, 2)
	want := []string{"./a", "./b ./c ./d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shards = %v, want %v", got, want)
	}
	if empty := balanceShards(nil, nil, 8); empty == nil || len(empty) != 0 {
		t.Fatalf("empty gave %#v, want non-nil empty slice", empty)
	}
}

func TestSubpackageExclusionsSkipOnlyUnrequestedChildren(t *testing.T) {
	root := t.TempDir()
	for _, directory := range []string{
		"internal/pkg/child_a",
		"internal/pkg/child_b/grandchild",
		"internal/pkg/child_c",
		"internal/pkg/testdata",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(directory)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := subpackageExclusions(root, []string{"./internal/pkg", "./internal/pkg/child_b"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"^internal/pkg/child_a/",
		"^internal/pkg/child_b/grandchild/",
		"^internal/pkg/child_c/",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("exclusions = %v, want %v", got, want)
	}
}

func TestReadBaseExclusionsMatchesRepoConfig(t *testing.T) {
	root := filepath.Join("..", "..")
	got, err := readBaseExclusions(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/db/record/.*",
		"internal/testutil/.*",
		"internal/i18n/messages_.*",
		"cmd/.*",
		".*_test\\.go$",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("base exclusions = %v, want %v", got, want)
	}
}
