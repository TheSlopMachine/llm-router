package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

var (
	allHarnesses = []string{"agy", "claude", "codex", "opencode"}
	allProbes    = []string{"core", "resume", "reasoning", "deny", "slug-diag"}
	safeSlugRe   = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
)

const (
	defaultTimeout   = 4 * time.Minute
	defaultWorkers   = 4
	defaultModelPick = "best"
)

type pluginTarget struct {
	Raw      string
	Provider string
	Model    string
}

type config struct {
	Plugins         []pluginTarget
	Harnesses       []string
	OutputDirectory string
	AdminURL        string
	PublicURL       string
	DockerHost      string
	Timeout         time.Duration
	Workers         int
	ModelPick       string
	Probes          map[string]bool
	HarnessVersions map[string]string
	NoSkip          bool
	RunID           string
}

func loadConfig() (config, error) {
	rawPlugins := strings.TrimSpace(os.Getenv("PLUGINS"))
	if rawPlugins == "" {
		return config{}, errors.New("PLUGINS is required (for example: PLUGINS=\"google kiro\")")
	}
	plugins, err := parsePluginTargets(rawPlugins)
	if err != nil {
		return config{}, err
	}

	rawOutput := strings.TrimSpace(os.Getenv("OUTPUT"))
	if rawOutput == "" {
		return config{}, errors.New("OUTPUT is required (for example: OUTPUT=\"/path/to/reports\")")
	}
	outputDirectory, err := prepareOutputDirectory(rawOutput)
	if err != nil {
		return config{}, err
	}

	harnesses, err := parseHarnesses(os.Getenv("HARNESSES"))
	if err != nil {
		return config{}, err
	}

	probes, err := parseProbes(os.Getenv("DEBUG_MATRIX_PROBES"))
	if err != nil {
		return config{}, err
	}

	timeout := defaultTimeout
	if raw := strings.TrimSpace(os.Getenv("DEBUG_MATRIX_TIMEOUT")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return config{}, fmt.Errorf("invalid DEBUG_MATRIX_TIMEOUT %q: want a positive duration like 4m", raw)
		}
		timeout = parsed
	}

	workers := defaultWorkers
	if raw := strings.TrimSpace(os.Getenv("DEBUG_MATRIX_WORKERS")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			return config{}, fmt.Errorf("invalid DEBUG_MATRIX_WORKERS %q: want a positive integer", raw)
		}
		workers = parsed
	}

	modelPick := strings.ToLower(strings.TrimSpace(shared.Getenv("DEBUG_MATRIX_MODEL_PICK", defaultModelPick)))
	if modelPick != "best" && modelPick != "cheapest" {
		return config{}, fmt.Errorf("invalid DEBUG_MATRIX_MODEL_PICK %q: want best or cheapest", modelPick)
	}

	adminURL := strings.TrimSuffix(strings.TrimSpace(os.Getenv("DEBUG_MATRIX_ADMIN_URL")), "/")
	if adminURL == "" {
		adminURL = shared.AdminBaseURL()
	}
	publicURL := strings.TrimSuffix(strings.TrimSpace(os.Getenv("DEBUG_MATRIX_PUBLIC_URL")), "/")
	if publicURL == "" {
		publicURL = "http://127.0.0.1:" + shared.DevBackendPort
	}

	versions := map[string]string{
		"agy":      normalizeVersion(os.Getenv("AGY_VERSION")),
		"claude":   normalizeVersion(os.Getenv("CLAUDE_VERSION")),
		"codex":    normalizeVersion(os.Getenv("CODEX_VERSION")),
		"opencode": normalizeVersion(os.Getenv("OPENCODE_VERSION")),
	}
	if err := validateVersions(versions); err != nil {
		return config{}, err
	}

	runID := time.Now().UTC().Format("20060102-150405")
	return config{
		Plugins:         plugins,
		Harnesses:       harnesses,
		OutputDirectory: outputDirectory,
		AdminURL:        adminURL,
		PublicURL:       publicURL,
		DockerHost:      strings.TrimSpace(os.Getenv("DEBUG_MATRIX_DOCKER_HOST")),
		Timeout:         timeout,
		Workers:         workers,
		ModelPick:       modelPick,
		Probes:          probes,
		HarnessVersions: versions,
		NoSkip:          shared.IsNoSkip(),
		RunID:           runID,
	}, nil
}

func normalizeVersion(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "latest"
	}
	return trimmed
}

var validVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func validateVersions(versions map[string]string) error {
	for harness, version := range versions {
		if !validVersionRe.MatchString(version) {
			return fmt.Errorf("invalid %s_VERSION %q: use latest or a package version token", strings.ToUpper(harness), version)
		}
	}
	return nil
}

func splitList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(character rune) bool {
		return character == ',' || character == ' ' || character == '\t' || character == '\n' || character == '\r'
	})
	output := make([]string, 0, len(fields))
	for _, field := range fields {
		trimmed := strings.TrimSpace(field)
		if trimmed != "" {
			output = append(output, trimmed)
		}
	}
	return output
}

func parsePluginTargets(raw string) ([]pluginTarget, error) {
	items := splitList(raw)
	if len(items) == 0 {
		return nil, errors.New("PLUGINS must name at least one plugin or provider/model")
	}
	seen := map[string]bool{}
	targets := make([]pluginTarget, 0, len(items))
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		provider, model, hasSlash := strings.Cut(item, "/")
		provider = strings.TrimSpace(provider)
		model = strings.TrimSpace(model)
		if provider == "" {
			return nil, fmt.Errorf("invalid PLUGINS entry %q", item)
		}
		if hasSlash && model == "" {
			return nil, fmt.Errorf("invalid PLUGINS entry %q: missing model after '/'", item)
		}
		targets = append(targets, pluginTarget{
			Raw:      item,
			Provider: provider,
			Model:    model,
		})
	}
	return targets, nil
}

func parseHarnesses(raw string) ([]string, error) {
	items := splitList(raw)
	if len(items) == 0 {
		return append([]string(nil), allHarnesses...), nil
	}
	seen := map[string]bool{}
	harnesses := make([]string, 0, len(items))
	for _, item := range items {
		normalized := strings.ToLower(item)
		if normalized == "all" {
			return append([]string(nil), allHarnesses...), nil
		}
		if normalized == "antigravity" {
			normalized = "agy"
		}
		switch normalized {
		case "agy", "claude", "codex", "opencode":
		default:
			return nil, fmt.Errorf("unknown HARNESSES entry %q (want agy, claude, codex or opencode)", item)
		}
		if !seen[normalized] {
			seen[normalized] = true
			harnesses = append(harnesses, normalized)
		}
	}
	return harnesses, nil
}

func parseProbes(raw string) (map[string]bool, error) {
	items := splitList(raw)
	selected := map[string]bool{}
	if len(items) == 0 {
		for _, probe := range allProbes {
			selected[probe] = true
		}
		return selected, nil
	}
	valid := map[string]bool{}
	for _, probe := range allProbes {
		valid[probe] = true
	}
	for _, item := range items {
		normalized := strings.ToLower(item)
		if normalized == "all" {
			for _, probe := range allProbes {
				selected[probe] = true
			}
			return selected, nil
		}
		if !valid[normalized] {
			return nil, fmt.Errorf("unknown DEBUG_MATRIX_PROBES entry %q (want %s)", item, strings.Join(allProbes, ", "))
		}
		selected[normalized] = true
	}
	return selected, nil
}

// prepareOutputDirectory creates only the leaf directory when missing and
// fails if the parent directory does not exist or if OUTPUT is a regular file.
func prepareOutputDirectory(raw string) (string, error) {
	expanded, err := shared.ExpandPath(raw)
	if err != nil {
		return "", fmt.Errorf("expand OUTPUT %q: %w", raw, err)
	}
	resolved, err := shared.RootPath(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve OUTPUT %q: %w", raw, err)
	}
	cleaned := filepath.Clean(resolved)
	info, err := os.Stat(cleaned)
	if err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("OUTPUT %q exists and is not a directory", cleaned)
		}
		return cleaned, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect OUTPUT %q: %w", cleaned, err)
	}
	parent := filepath.Dir(cleaned)
	parentInfo, err := os.Stat(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("parent directory %q of OUTPUT %q does not exist", parent, cleaned)
		}
		return "", fmt.Errorf("inspect parent directory %q of OUTPUT %q: %w", parent, cleaned, err)
	}
	if !parentInfo.IsDir() {
		return "", fmt.Errorf("parent %q of OUTPUT %q is not a directory", parent, cleaned)
	}
	if err := os.Mkdir(cleaned, 0o755); err != nil {
		return "", fmt.Errorf("create OUTPUT directory %q: %w", cleaned, err)
	}
	return cleaned, nil
}

func sanitizeSlug(raw string) string {
	cleaned := strings.Trim(safeSlugRe.ReplaceAllString(raw, "_"), "_")
	if cleaned == "" {
		return "target"
	}
	return cleaned
}
