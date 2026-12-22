// Package shared holds helpers common to all scripts.
package shared

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Frontend is the JSON pidfile of the vite server, written by start and
// read by stop and status. The backend needs none: `llm-router daemon`
// finds it through its instance lock.
type Frontend struct {
	PID      int    `json:"pid"`
	Path     string `json:"path,omitempty"`
	VitePort int    `json:"vitePort"`
}

// RootDir returns the repository root: nearest ancestor of workdir containing go.mod
// alongside the internal/ tree. The go.mod check alone is not enough:
// scripts/ is a separate Go module nested inside the repository.
func RootDir() (string, error) {
	workdir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	ancestorDirectory := workdir
	for range 8 {
		if _, err := os.Stat(filepath.Join(ancestorDirectory, "go.mod")); err == nil {
			if fileInfo, err := os.Stat(filepath.Join(ancestorDirectory, "internal")); err == nil && fileInfo.IsDir() {
				return ancestorDirectory, nil
			}
		}
		parent := filepath.Dir(ancestorDirectory)
		if parent == ancestorDirectory {
			break
		}
		ancestorDirectory = parent
	}
	return "", fmt.Errorf("repository root not found (no go.mod with internal/ above %s)", workdir)
}

// DefaultPidFile is the vite pidfile in the dev state directory.
func DefaultPidFile() string {
	return filepath.Join(StateDirectory(), "llm-router-frontend.dev.pid")
}

// DefaultFrontendLog is the vite log in the dev state directory.
func DefaultFrontendLog() string {
	return filepath.Join(StateDirectory(), "llm-router-frontend.dev.log")
}

// DevBackendPort is the fixed dev backend listener. Vite serves the user
// PORT (dashboard SPA); the backend serves both JSON APIs plus
// redirect-only SPA there. Release builds use PORT for everything.
const DevBackendPort = "38081"

// DevAdminPort is the fixed dev admin listener: same JSON API without
// authentication, loopback only. Enabled by default under `make` via
// ADMIN_PORT; empty ADMIN_PORT disables it.
const DevAdminPort = "38082"

// StartParams records the variables of the last start next to the
// pidfile, so restart relaunches with the same configuration.
type StartParams struct {
	DatabasePath        string `json:"database_path"`
	CachePath           string `json:"cache_path"`
	EventsPath          string `json:"events_path"`
	ConfigurationFile   string `json:"configuration_file"`
	Host                string `json:"host"`
	Port                string `json:"port"`
	AdminPort           string `json:"admin_port"`
	LogLevel            string `json:"log_level"`
	EventsRetentionDays string `json:"events_retention_days"`
	// Lua holds the LuaVariables by name.
	Lua map[string]string `json:"lua"`
}

// ParamsFileFor returns the params file path next to the given pidfile.
func ParamsFileFor(pidFile string) string {
	return filepath.Join(filepath.Dir(pidFile), "llm-router.dev.params.json")
}

// WriteStartParams persists the start parameters.
func WriteStartParams(pidFile string, parameters StartParams) error {
	raw, err := json.MarshalIndent(parameters, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(ParamsFileFor(pidFile), append(raw, '\n'), 0644)
}

// ReadStartParams reads the recorded start parameters.
func ReadStartParams(pidFile string) (*StartParams, error) {
	raw, err := os.ReadFile(ParamsFileFor(pidFile))
	if err != nil {
		return nil, err
	}
	var parameters StartParams
	if err := json.Unmarshal(raw, &parameters); err != nil {
		return nil, err
	}
	return &parameters, nil
}

// StartParamsFromEnvironment reads the start parameters from the make
// variables. Empty paths leave the defaults of the development profile.
func StartParamsFromEnvironment() StartParams {
	lua := make(map[string]string, len(LuaVariables))
	for _, name := range LuaVariables {
		lua[name] = Getenv(name, "")
	}
	return StartParams{
		DatabasePath:        GetenvPath("DB_PATH", ""),
		CachePath:           GetenvPath("CACHE_PATH", ""),
		EventsPath:          GetenvPath("EVENTS_PATH", ""),
		ConfigurationFile:   GetenvPath("CONFIGURATION_FILE", ""),
		Host:                Getenv("HOST", "localhost"),
		Port:                Getenv("PORT", "38080"),
		AdminPort:           Getenv("ADMIN_PORT", DevAdminPort),
		LogLevel:            NormalizeLogLevel(Getenv("LOG_LEVEL", "info")),
		EventsRetentionDays: Getenv("EVENTS_RETENTION_DAYS", ""),
		Lua:                 lua,
	}
}

// RecordedStartParams returns the parameters of the last start, else the
// make variables. Stop and status use them to find the same instance.
func RecordedStartParams(pidFile string) StartParams {
	if recorded, err := ReadStartParams(pidFile); err == nil {
		return *recorded
	}
	return StartParamsFromEnvironment()
}

// ReadPidFile parses the vite pidfile.
func ReadPidFile(path string) (*Frontend, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var frontend Frontend
	if err := json.Unmarshal(raw, &frontend); err != nil {
		return nil, fmt.Errorf("parse pidfile %s: %w", path, err)
	}
	return &frontend, nil
}

// WritePidFile records the vite server.
func WritePidFile(path string, frontend Frontend) error {
	raw, err := json.MarshalIndent(frontend, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0644)
}

// Stepf prints a "[>] ..." progress line.
func Stepf(format string, args ...any) { fmt.Printf("[>] "+format+"\n", args...) }

// OKf prints an "[OK] ..." success line.
func OKf(format string, args ...any) { fmt.Printf("[OK] "+format+"\n", args...) }

// Failf prints a "[FAIL] ..." line to stderr and exits non-zero.
func Failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[FAIL] "+format+"\n", args...)
	os.Exit(1)
}
