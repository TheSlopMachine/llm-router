package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

const gremlinsPackage = "github.com/go-gremlins/gremlins/cmd/gremlins@v0.8.0"

var defaultMutationPackages = []string{
	"./internal/errors",
	"./internal/models",
	"./internal/credentialcipher",
	"./internal/netguard",
	"./internal/services/token",
	"./internal/services/virtual",
	"./providers/virtual",
	"./internal/services/router",
	"./internal/api/v1",
	"./internal/services/datamanagement",
	"./internal/adapters/generic",
}

func main() {
	root, err := shared.RootDir()
	if err != nil {
		shared.Failf("%v", err)
	}
	arguments, packages := buildArguments()
	diff := strings.TrimSpace(os.Getenv("MUTATION_DIFF"))
	if diff != "" {
		explicit := strings.Fields(os.Getenv("MUTATION_PKG"))
		changed, err := resolveDiffPackages(root, diff, explicit)
		if err != nil {
			shared.Failf("resolve diff packages: %v", err)
		}
		packages = changed
		arguments = replaceTrailingPackages(arguments, len(explicit), defaultMutationPackages, packages)
	}
	if planOutput := strings.TrimSpace(os.Getenv("MUTATION_PLAN_OUTPUT")); planOutput != "" {
		writePlan(root, planOutput, packages)
		return
	}
	if len(packages) == 0 {
		shared.OKf("mutation-test skipped: no mutatable Go files changed since %s", diff)
		return
	}
	if err := shared.EnsureEmbedStub(root, shared.Getenv("HOST", "localhost"), shared.Getenv("PORT", "38080")); err != nil {
		shared.Failf("embed stub: %v", err)
	}

	shared.Stepf("Running mutation tests (%s)...", strings.Join(packages, " "))

	binary, prefix := resolveGremlinsBinary()
	command := exec.Command(binary, append(prefix, arguments...)...)
	command.Dir = root
	command.Env = shared.EnvWithoutGowork()
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		shared.Failf("mutation-test: %v", err)
	}
	shared.OKf("mutation-test passed")
}

// writePlan writes the packages as a JSON array of at most MUTATION_SHARDS
// space-separated groups, one per CI job. Nothing to mutate gives [].
func writePlan(root, output string, packages []string) {
	shards := 1
	if raw := strings.TrimSpace(os.Getenv("MUTATION_SHARDS")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			shared.Failf("MUTATION_SHARDS must be a positive integer, got %q", raw)
		}
		shards = parsed
	}
	encoded, err := json.Marshal(shardPackages(packages, shards))
	if err != nil {
		shared.Failf("encode mutation plan: %v", err)
	}
	if !filepath.IsAbs(output) {
		output = filepath.Join(root, output)
	}
	if err := os.WriteFile(output, append(encoded, '\n'), 0o644); err != nil {
		shared.Failf("write mutation plan: %v", err)
	}
	shared.OKf("mutation plan: %d packages in %s", len(packages), output)
}

// shardPackages deals the packages round-robin into at most shards groups,
// so the groups differ in size by one package at most.
func shardPackages(packages []string, shards int) []string {
	groups := make([][]string, min(shards, len(packages)))
	for i, pkg := range packages {
		groups[i%len(groups)] = append(groups[i%len(groups)], pkg)
	}
	joined := make([]string, len(groups))
	for i, group := range groups {
		joined[i] = strings.Join(group, " ")
	}
	return joined
}

func replaceTrailingPackages(arguments []string, explicitCount int, defaults, replacement []string) []string {
	tail := explicitCount
	if tail == 0 {
		tail = len(defaults)
	}
	if tail > len(arguments) {
		tail = len(arguments)
	}
	base := append([]string{}, arguments[:len(arguments)-tail]...)
	return append(base, replacement...)
}

func resolveDiffPackages(root, diffRef string, explicitPackages []string) ([]string, error) {
	command := exec.Command("git", "diff", "--name-only", "--diff-filter=ACMR", diffRef, "--", "*.go")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %w", diffRef, err)
	}
	var existing []string
	for _, line := range strings.Split(string(output), "\n") {
		relative := filepath.ToSlash(strings.TrimSpace(line))
		if relative == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(relative))); err != nil {
			continue
		}
		existing = append(existing, relative)
	}
	return filterDiffFilesToPackages(existing, explicitPackages), nil
}

func filterDiffFilesToPackages(files []string, explicitPackages []string) []string {
	seen := make(map[string]struct{})
	for _, raw := range files {
		path := filepath.ToSlash(strings.TrimSpace(raw))
		if path == "" || isExcludedMutationFile(path) {
			continue
		}
		directory := filepath.ToSlash(filepath.Dir(path))
		pkg := "."
		if directory != "." && directory != "" {
			pkg = "./" + strings.TrimPrefix(directory, "./")
		}
		if len(explicitPackages) > 0 && !packageMatchesExplicit(pkg, explicitPackages) {
			continue
		}
		seen[pkg] = struct{}{}
	}
	packages := make([]string, 0, len(seen))
	for pkg := range seen {
		packages = append(packages, pkg)
	}
	sort.Strings(packages)
	return packages
}

func isExcludedMutationFile(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	for _, prefix := range []string{
		"scripts/",
		"internal/testutil/",
		"internal/db/record/",
		"cmd/",
		"internal/i18n/messages_",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func packageMatchesExplicit(pkg string, explicitPackages []string) bool {
	for _, candidate := range explicitPackages {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if candidate == "./..." || candidate == pkg {
			return true
		}
		if strings.HasSuffix(candidate, "/...") {
			prefix := strings.TrimSuffix(candidate, "/...")
			if pkg == prefix || strings.HasPrefix(pkg, prefix+"/") {
				return true
			}
		}
	}
	return false
}

func resolveGremlinsBinary() (string, []string) {
	if path, err := exec.LookPath("gremlins"); err == nil {
		return path, nil
	}
	return "go", []string{"run", gremlinsPackage}
}

func buildArguments() (arguments, packages []string) {
	arguments = []string{"unleash"}
	if diff := strings.TrimSpace(os.Getenv("MUTATION_DIFF")); diff != "" {
		arguments = append(arguments, "--diff", diff)
	}
	if isTruthy(os.Getenv("MUTATION_DRY_RUN")) {
		arguments = append(arguments, "--dry-run")
	}
	if isTruthy(os.Getenv("MUTATION_TEST_SELECTION")) {
		arguments = append(arguments, "--test-selection")
	}
	if threshold := strings.TrimSpace(os.Getenv("MUTATION_THRESHOLD")); threshold != "" {
		arguments = append(arguments, "--threshold-efficacy", threshold)
	}
	if statuses := strings.TrimSpace(os.Getenv("MUTATION_STATUSES")); statuses != "" {
		arguments = append(arguments, "--output-statuses", statuses)
	}
	if diffStatuses := strings.TrimSpace(os.Getenv("MUTATION_DIFF_STATUSES")); diffStatuses != "" {
		arguments = append(arguments, "--output-diff-statuses", diffStatuses)
	}
	if mutant := strings.TrimSpace(os.Getenv("MUTATION_MUTANT")); mutant != "" {
		arguments = append(arguments, "--mutant", mutant)
	}
	if output := strings.TrimSpace(os.Getenv("MUTATION_OUTPUT")); output != "" {
		arguments = append(arguments, "--output", output)
	}
	rawPackages := strings.Fields(os.Getenv("MUTATION_PKG"))
	if len(rawPackages) == 0 {
		packages = append(packages, defaultMutationPackages...)
	} else {
		packages = rawPackages
	}
	arguments = append(arguments, packages...)
	return arguments, packages
}

func isTruthy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
