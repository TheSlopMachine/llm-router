package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

const (
	modeLive = "live"
	modeMock = "mock"
)

var validTargets = map[string]bool{
	"auth":       true,
	"models":     true,
	"openai":     true,
	"responses":  true,
	"assistants": true,
	"anthropic":  true,
	"google":     true,
	"dialogue":   true,
	"negative":   true,
	"safety":     true,
	"virtual":    true,
	"dashboard":  true,
	"media":      true,
}

var defaultLiveTargets = []string{
	"auth", "models", "openai", "responses", "assistants",
	"anthropic", "google", "dialogue", "negative", "safety",
	"virtual", "dashboard",
}

var validScenarios = map[string]bool{
	"multi-turn":         true,
	"structural-edit":    true,
	"external-detour":    true,
	"rewind":             true,
	"image-attachment":   true,
	"invalid-json":       true,
	"invalid-schema":     true,
	"unsupported-params": true,
	"non-user-ending":    true,
	"safety-filter":      true,
}

type configuration struct {
	mode             string
	adminURL         string
	publicURL        string
	plugins          []string
	targets          map[string]bool
	scenarios        map[string]bool
	store            string
	sources          map[string]string
	virtualModelName string
	timeout          time.Duration
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func adminBaseURL() string {
	if value := strings.TrimSpace(os.Getenv("E2E_ADMIN_URL")); value != "" {
		return strings.TrimSuffix(value, "/")
	}
	return fmt.Sprintf("http://127.0.0.1:%s", getenv("ADMIN_PORT", shared.DevAdminPort))
}

func publicBaseURL() string {
	if value := strings.TrimSpace(os.Getenv("E2E_PUBLIC_URL")); value != "" {
		return strings.TrimSuffix(value, "/")
	}
	return fmt.Sprintf("http://%s:%s", getenv("HOST", "localhost"), shared.DevBackendPort)
}

func loadConfig() (configuration, error) {
	mode := strings.ToLower(strings.TrimSpace(getenv("E2E_MODE", modeMock)))
	if mode != modeLive && mode != modeMock {
		return configuration{}, fmt.Errorf("unknown E2E_MODE %q (want %s or %s)", mode, modeLive, modeMock)
	}

	// One scenario, every model it tries and every retry included, gets
	// this budget. Measured over 586 passing checks: 99% end within 44 s.
	timeout := 60 * time.Second
	if rawTimeout := strings.TrimSpace(os.Getenv("E2E_TIMEOUT")); rawTimeout != "" {
		parsed, err := time.ParseDuration(rawTimeout)
		if err != nil || parsed <= 0 {
			return configuration{}, fmt.Errorf("invalid E2E_TIMEOUT %q: want a positive duration", rawTimeout)
		}
		timeout = parsed
	}

	targets, err := parseTargets(getenv("E2E_TARGETS", ""), mode)
	if err != nil {
		return configuration{}, err
	}
	scenarios, err := parseScenarios(getenv("E2E_SCENARIOS", "all"))
	if err != nil {
		return configuration{}, err
	}

	defaultStore := shared.DefaultStoreDir()
	if mode == modeMock {
		defaultStore = filepath.Join("..", "test", "e2e", "plugins")
	}
	store := getenv("E2E_STORE_DIR", defaultStore)
	sources, err := discoverPlugins(store)
	if err != nil {
		return configuration{}, err
	}

	plugins, err := parsePlugins(getenv("E2E_PLUGINS", "all"), sources)
	if err != nil {
		return configuration{}, err
	}

	return configuration{
		mode:             mode,
		adminURL:         adminBaseURL(),
		publicURL:        publicBaseURL(),
		plugins:          plugins,
		targets:          targets,
		scenarios:        scenarios,
		store:            store,
		sources:          sources,
		virtualModelName: "e2e-vm-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		timeout:          timeout,
	}, nil
}

func parseTargets(raw, mode string) (map[string]bool, error) {
	targets := map[string]bool{}
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		if mode == modeMock {
			for target := range validTargets {
				targets[target] = true
			}
			return targets, nil
		}
		for _, target := range defaultLiveTargets {
			targets[target] = true
		}
		return targets, nil
	}
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == "all" {
			for target := range validTargets {
				targets[target] = true
			}
			return targets, nil
		}
		if !validTargets[entry] {
			return nil, fmt.Errorf("unknown E2E_TARGETS entry %q", entry)
		}
		targets[entry] = true
	}
	return targets, nil
}

func parseScenarios(raw string) (map[string]bool, error) {
	scenarios := map[string]bool{}
	for _, entry := range strings.Split(strings.ToLower(raw), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == "all" {
			for scenario := range validScenarios {
				scenarios[scenario] = true
			}
			return scenarios, nil
		}
		if !validScenarios[entry] {
			return nil, fmt.Errorf("unknown E2E_SCENARIOS entry %q", entry)
		}
		scenarios[entry] = true
	}
	return scenarios, nil
}

func parsePlugins(raw string, sources map[string]string) ([]string, error) {
	var plugins []string
	seen := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		plugin := strings.ToLower(strings.TrimSpace(entry))
		if plugin == "" {
			continue
		}
		if plugin == "all" {
			return sortedKeys(sources), nil
		}
		if _, ok := sources[plugin]; !ok {
			return nil, fmt.Errorf("unknown E2E_PLUGINS entry %q (available: %s)", plugin, strings.Join(sortedKeys(sources), ", "))
		}
		if !seen[plugin] {
			seen[plugin] = true
			plugins = append(plugins, plugin)
		}
	}
	return plugins, nil
}

func discoverPlugins(storeDir string) (map[string]string, error) {
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		return nil, fmt.Errorf("plugin store %q: %w", storeDir, err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lua") {
			continue
		}
		path := filepath.Join(storeDir, entry.Name())
		source, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("plugin source %q: %w", path, err)
		}
		key := registerKey(source)
		if key == "" {
			key = strings.TrimSuffix(entry.Name(), ".lua")
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			continue
		}
		if prev, dup := sources[key]; dup {
			return nil, fmt.Errorf("plugin type %q from %q and %q", key, prev, path)
		}
		sources[key] = path
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("plugin store %q holds no .lua files", storeDir)
	}
	return sources, nil
}

func registerKey(source []byte) string {
	for _, line := range strings.Split(string(source), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		rest, ok := strings.CutPrefix(trimmed, "llm_router.register(")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if len(rest) < 2 || (rest[0] != '"' && rest[0] != '\'') {
			continue
		}
		if end := strings.IndexByte(rest[1:], rest[0]); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	return ""
}

func sortedKeys(sources map[string]string) []string {
	keys := make([]string, 0, len(sources))
	for key := range sources {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
