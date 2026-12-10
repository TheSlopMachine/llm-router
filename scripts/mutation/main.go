package main

import (
	"os"
	"os/exec"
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
