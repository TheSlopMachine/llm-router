package shared

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/TheSlopMachine/lifecycle/configuration"
	"github.com/TheSlopMachine/lifecycle/packaging"
	"github.com/TheSlopMachine/lifecycle/release"
)

// notRunningExitCode is the exit code of `llm-router daemon status` for a
// stopped server.
const notRunningExitCode = 3

// settingVariables are the make variables that carry router settings. The
// backend reads each one with the LLM_ROUTER_ prefix, so the plain names
// never reach it. CONFIGURATION_FILE is the framework's file variable.
var settingVariables = append([]string{
	"HOST", "PORT", "ADMIN_PORT", "LOG_LEVEL", "DB_PATH", "CACHE_PATH", "EVENTS_PATH",
	"EVENTS_RETENTION_DAYS", "DEV_UI_REDIRECT", configuration.FileVariable,
}, LuaVariables...)

// LuaVariables are the make variables of the Lua runtime settings.
var LuaVariables = []string{
	"LUA_POOL_BUCKET_SIZE", "LUA_STATE_MEMORY_LIMIT", "LUA_STATE_RETAINED_LIMIT",
	"LUA_PLUGIN_IDLE_MEMORY_LIMIT", "LUA_STATE_IDLE_TIMEOUT",
}

// DevelopmentBinary is the dev backend binary, in the dev state directory.
// It lives as long as the backend it runs, so stop always finds it.
func DevelopmentBinary() string {
	return filepath.Join(StateDirectory(), "bin", packaging.BinaryName(ProgramName, runtime.GOOS))
}

// BuildBackend builds the backend next to the dev binary and moves it into
// place. A running backend keeps its old file until it restarts. A build
// error leaves the old binary in place.
func BuildBackend(root string) error {
	binary := DevelopmentBinary()
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(binary), err)
	}
	staging := release.Sibling(binary, "update")
	build := exec.Command("go", "build", "-o", staging, ".")
	build.Dir = root
	// Project-root builds run in the workspace: GOWORK=off applies to the
	// scripts module only and must not leak into this command.
	build.Env = EnvWithoutGowork()
	if output, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("backend build: %w\n%s", err, output)
	}
	if _, err := release.Swap(binary, staging); err != nil {
		return errors.Join(err, release.Discard(staging))
	}
	return nil
}

// Settings returns the backend settings of params: the fixed backend port,
// the redirect to vite and every recorded value that is set.
func (params StartParams) Settings(vitePort string) map[string]string {
	settings := map[string]string{
		"HOST":                     params.Host,
		"PORT":                     DevBackendPort,
		"ADMIN_PORT":               params.AdminPort,
		"LOG_LEVEL":                params.LogLevel,
		"DB_PATH":                  params.DatabasePath,
		"CACHE_PATH":               params.CachePath,
		"EVENTS_PATH":              params.EventsPath,
		"EVENTS_RETENTION_DAYS":    params.EventsRetentionDays,
		"DEV_UI_REDIRECT":          fmt.Sprintf("http://%s:%s", params.Host, vitePort),
		configuration.FileVariable: params.ConfigurationFile,
	}
	maps.Copy(settings, params.Lua)
	for name, value := range settings {
		if strings.TrimSpace(value) == "" {
			delete(settings, name)
		}
	}
	return settings
}

// BackendEnvironment returns the environment of the dev backend: the
// parent environment without the plain setting names, the development
// profile and the prefixed settings.
func BackendEnvironment(settings map[string]string) []string {
	prefix := configuration.Prefix(ProgramName)
	var environment []string
	for _, entry := range EnvWithoutGowork() {
		name, _, _ := strings.Cut(entry, "=")
		if isSettingVariable(name) || strings.HasPrefix(name, prefix) {
			continue
		}
		environment = append(environment, entry)
	}
	environment = append(environment, prefix+configuration.ProfileVariable+"=development")
	for name, value := range settings {
		environment = append(environment, prefix+name+"="+value)
	}
	return environment
}

func isSettingVariable(name string) bool {
	for _, variable := range settingVariables {
		if strings.EqualFold(name, variable) {
			return true
		}
	}
	return false
}

// RunBackend runs the dev binary on the terminal and returns its exit code.
func RunBackend(root string, settings map[string]string, arguments ...string) (int, error) {
	command := exec.Command(DevelopmentBinary(), arguments...)
	command.Dir = root
	command.Env = BackendEnvironment(settings)
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return exitCode(command.Run())
}

// BackendOutput runs the dev binary and returns what it printed to stdout.
// Its stderr goes to the terminal.
func BackendOutput(root string, settings map[string]string, arguments ...string) (string, int, error) {
	command := exec.Command(DevelopmentBinary(), arguments...)
	command.Dir = root
	command.Env = BackendEnvironment(settings)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = os.Stderr
	code, err := exitCode(command.Run())
	return output.String(), code, err
}

// BackendRunning reports whether the dev backend holds its instance lock.
// Without a dev binary nothing was ever started from it.
func BackendRunning(root string, settings map[string]string) (bool, error) {
	if _, err := os.Stat(DevelopmentBinary()); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	output, code, err := BackendOutput(root, settings, "daemon", "status")
	switch {
	case err != nil:
		return false, err
	case code == 0:
		return true, nil
	case code == notRunningExitCode:
		return false, nil
	}
	return false, fmt.Errorf("daemon status exited with %d:\n%s", code, output)
}

// exitCode turns the result of Run into an exit code. Only a failure to
// start the process is an error.
func exitCode(err error) (int, error) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	}
	return 0, err
}
