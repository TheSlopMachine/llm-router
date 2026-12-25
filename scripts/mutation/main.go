package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	var weights map[string]int
	if diff != "" {
		explicit := strings.Fields(os.Getenv("MUTATION_PKG"))
		changed, changedWeights, err := resolveDiffPackages(root, diff, explicit)
		if err != nil {
			shared.Failf("resolve diff packages: %v", err)
		}
		packages = changed
		weights = changedWeights
		arguments = replaceTrailingPackages(arguments, len(explicit), defaultMutationPackages, packages)
	}
	if planOutput := strings.TrimSpace(os.Getenv("MUTATION_PLAN_OUTPUT")); planOutput != "" {
		writePlan(root, planOutput, packages, weights)
		return
	}
	if len(packages) == 0 {
		shared.OKf("mutation-test skipped: no mutatable Go files changed since %s", diff)
		return
	}
	arguments, err = appendSubpackageExclusions(root, arguments, packages)
	if err != nil {
		shared.Failf("exclude subpackages: %v", err)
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
func writePlan(root, output string, packages []string, weights map[string]int) {
	shards := 1
	if raw := strings.TrimSpace(os.Getenv("MUTATION_SHARDS")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			shared.Failf("MUTATION_SHARDS must be a positive integer, got %q", raw)
		}
		shards = parsed
	}
	var groups []string
	if len(weights) > 0 {
		groups = balanceShards(packages, weights, shards)
	} else {
		groups = shardPackages(packages, shards)
	}
	encoded, err := json.Marshal(groups)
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

// balanceShards assigns packages largest-weight-first to the lightest shard so
// a package with a large diff does not stack onto several others.
func balanceShards(packages []string, weights map[string]int, shards int) []string {
	if len(packages) == 0 {
		return []string{}
	}
	ordered := append([]string(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		if weights[ordered[i]] != weights[ordered[j]] {
			return weights[ordered[i]] > weights[ordered[j]]
		}
		return ordered[i] < ordered[j]
	})
	count := min(shards, len(ordered))
	groups := make([][]string, count)
	totals := make([]int, count)
	for _, pkg := range ordered {
		lightest := 0
		for index := 1; index < count; index++ {
			if totals[index] < totals[lightest] {
				lightest = index
			}
		}
		groups[lightest] = append(groups[lightest], pkg)
		totals[lightest] += weights[pkg]
	}
	joined := make([]string, count)
	for index, group := range groups {
		sort.Strings(group)
		joined[index] = strings.Join(group, " ")
	}
	return joined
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

func resolveDiffPackages(root, diffRef string, explicitPackages []string) ([]string, map[string]int, error) {
	command := exec.Command("git", "diff", "--numstat", "--diff-filter=ACMR", diffRef, "--", "*.go")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("git diff %s: %w", diffRef, err)
	}
	var existing []string
	lineCounts := make(map[string]int)
	for _, line := range strings.Split(string(output), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		relative := filepath.ToSlash(strings.TrimSpace(parts[2]))
		if relative == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(relative))); err != nil {
			continue
		}
		added, _ := strconv.Atoi(parts[0])
		deleted, _ := strconv.Atoi(parts[1])
		existing = append(existing, relative)
		lineCounts[relative] += added + deleted
	}
	packages := filterDiffFilesToPackages(existing, explicitPackages)
	weights := make(map[string]int, len(packages))
	for _, relative := range existing {
		if isExcludedMutationFile(relative) {
			continue
		}
		pkg := packageOfFile(relative)
		if len(explicitPackages) > 0 && !packageMatchesExplicit(pkg, explicitPackages) {
			continue
		}
		weights[pkg] += lineCounts[relative]
	}
	return packages, weights, nil
}

// appendSubpackageExclusions keeps gremlins v0.8.0 from recursing into
// subpackages outside the requested set. Passing --exclude-files on the CLI
// replaces .gremlins.yaml's list, so base patterns are repeated first.
func appendSubpackageExclusions(root string, arguments, packages []string) ([]string, error) {
	subExclusions, err := subpackageExclusions(root, packages)
	if err != nil || len(subExclusions) == 0 {
		return arguments, err
	}
	base, err := readBaseExclusions(root)
	if err != nil {
		return nil, err
	}
	flags := make([]string, 0, (len(base)+len(subExclusions))*2)
	for _, pattern := range append(base, subExclusions...) {
		flags = append(flags, "--exclude-files", pattern)
	}
	if len(arguments) == 0 {
		return flags, nil
	}
	updated := make([]string, 0, len(arguments)+len(flags))
	updated = append(updated, arguments[0])
	updated = append(updated, flags...)
	updated = append(updated, arguments[1:]...)
	return updated, nil
}

func subpackageExclusions(root string, packages []string) ([]string, error) {
	included := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		clean := normalizePackagePath(pkg)
		if clean == "" || strings.HasSuffix(clean, "...") {
			continue
		}
		included[clean] = true
	}
	seen := make(map[string]bool)
	var visit func(directory string) error
	visit = func(directory string) error {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(directory)))
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || name == "testdata" {
				continue
			}
			child := name
			if directory != "." {
				child = directory + "/" + name
			}
			if included[child] {
				continue
			}
			if hasIncludedDescendant(child, included) {
				if err := visit(child); err != nil {
					return err
				}
				continue
			}
			seen["^"+regexp.QuoteMeta(child)+"/"] = true
		}
		return nil
	}
	for pkg := range included {
		if err := visit(pkg); err != nil {
			return nil, err
		}
	}
	patterns := make([]string, 0, len(seen))
	for pattern := range seen {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)
	return patterns, nil
}

func normalizePackagePath(pkg string) string {
	clean := filepath.ToSlash(strings.TrimSpace(pkg))
	clean = strings.TrimPrefix(clean, "./")
	clean = strings.TrimSuffix(clean, "/")
	if clean == "" {
		return ""
	}
	return clean
}

func hasIncludedDescendant(directory string, included map[string]bool) bool {
	prefix := directory + "/"
	for candidate := range included {
		if strings.HasPrefix(candidate, prefix) {
			return true
		}
	}
	return false
}

func readBaseExclusions(root string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, ".gremlins.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read .gremlins.yaml: %w", err)
	}
	var patterns []string
	inList := false
	listIndent := 0
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if !inList {
			if trimmed == "exclude-files:" {
				inList = true
				listIndent = indent
			}
			continue
		}
		if indent <= listIndent {
			break
		}
		if !strings.HasPrefix(trimmed, "- ") {
			continue
		}
		item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
		if strings.HasPrefix(item, "\"") && strings.HasSuffix(item, "\"") {
			if unquoted, err := strconv.Unquote(item); err == nil {
				item = unquoted
			}
		} else if strings.HasPrefix(item, "'") && strings.HasSuffix(item, "'") {
			item = strings.TrimSuffix(strings.TrimPrefix(item, "'"), "'")
		}
		patterns = append(patterns, item)
	}
	return patterns, nil
}

func packageOfFile(path string) string {
	directory := filepath.ToSlash(filepath.Dir(path))
	if directory == "." || directory == "" {
		return "."
	}
	return "./" + strings.TrimPrefix(directory, "./")
}

func filterDiffFilesToPackages(files []string, explicitPackages []string) []string {
	seen := make(map[string]struct{})
	for _, raw := range files {
		path := filepath.ToSlash(strings.TrimSpace(raw))
		if path == "" || isExcludedMutationFile(path) {
			continue
		}
		pkg := packageOfFile(path)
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
