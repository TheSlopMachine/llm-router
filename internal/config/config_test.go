package config

import (
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/lifecycle/configuration"
	"github.com/TheSlopMachine/lifecycle/directories"
)

// resolve isolates the home directory, sets the given short keys through
// the environment, blanks every other key and resolves the configuration.
func resolve(t *testing.T, profile directories.Profile, values map[string]string) (configuration.Values, *Config, error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, variable := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "LLM_ROUTER_CONFIGURATION_FILE", "LLM_ROUTER_PROFILE"} {
		t.Setenv(variable, "")
	}
	for _, definition := range Schema.Definitions() {
		t.Setenv("LLM_ROUTER_"+definition.Name(), values[definition.Name()])
	}
	resolved, err := configuration.Resolve(configuration.Request{
		Name:           "llm-router",
		Schema:         Schema,
		Migrations:     Migrations,
		DefaultProfile: profile,
	})
	if err != nil {
		return configuration.Values{}, nil, err
	}
	result, err := FromValues(resolved.Values, resolved.Layout)
	return resolved.Values, result, err
}

func TestDefaults(t *testing.T) {
	_, result, err := resolve(t, directories.ProfileProduction, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.Addr != "localhost:8080" || result.AdminAddr != "" || result.LogLevel != LogLevelInfo ||
		result.EventsRetentionDays != 3 || result.MetricsRetention != 730*24*time.Hour || result.LuaPoolBucketSize != 16 {
		t.Errorf("defaults = %+v", result)
	}
	if filepath.Base(result.DBPath) != "llm-router.sqlite3" || filepath.Base(result.CredentialsKeyFile) != "credentials.key" {
		t.Errorf("paths = %s, %s", result.DBPath, result.CredentialsKeyFile)
	}
}

func TestMetricsRetention(t *testing.T) {
	values, result, err := resolve(t, directories.ProfileProduction, map[string]string{"METRICS_RETENTION": "90d"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.MetricsRetention != 90*24*time.Hour || formatDays(MetricsRetention.From(values)) != "90d" {
		t.Errorf("retention = %v", result.MetricsRetention)
	}
	for _, invalid := range []string{"90", "0d", "-1d", "1.5d", "12h", "d", "36501d"} {
		if _, _, err := resolve(t, directories.ProfileProduction, map[string]string{"METRICS_RETENTION": invalid}); err == nil {
			t.Errorf("%q is accepted", invalid)
		}
	}
}

func TestDevelopmentProfileKeepsDevelopmentFiles(t *testing.T) {
	_, result, err := resolve(t, directories.ProfileDevelopment, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	cases := map[string]string{
		result.DBPath:             "llm-router.dev.sqlite3",
		result.CachePath:          "llm-router.cache.dev.sqlite3",
		result.EventsPath:         "llm-router.events.dev.sqlite3",
		result.CredentialsKeyFile: "credentials.key",
	}
	for path, name := range cases {
		if filepath.Base(path) != name {
			t.Errorf("%s, want %s", path, name)
		}
	}
}

func TestAdminListenerBindsLoopback(t *testing.T) {
	_, result, err := resolve(t, directories.ProfileProduction, map[string]string{"HOST": "0.0.0.0", "ADMIN_PORT": "38082"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.AdminAddr != "127.0.0.1:38082" || result.Addr != "0.0.0.0:8080" {
		t.Errorf("addresses = %s, %s", result.AdminAddr, result.Addr)
	}
}

func TestChecks(t *testing.T) {
	cases := map[string]struct {
		values map[string]string
		want   error
	}{
		"same paths":         {map[string]string{"DB_PATH": "/data/a.sqlite3", "CACHE_PATH": "/data/A.sqlite3"}, ErrSamePath},
		"admin on same port": {map[string]string{"PORT": "9000", "ADMIN_PORT": "9000"}, ErrAdminPortUsed},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := resolve(t, directories.ProfileProduction, testCase.values); !errors.Is(err, testCase.want) {
				t.Errorf("resolve = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestLockPath(t *testing.T) {
	database := filepath.Join(t.TempDir(), "router.sqlite3")
	values, _, err := resolve(t, directories.ProfileProduction, map[string]string{"DB_PATH": database})
	if err != nil {
		t.Fatal(err)
	}
	if got := LockPath(values); got != database+".lock" {
		t.Errorf("LockPath = %q", got)
	}
}

func TestParseLogLevel(t *testing.T) {
	for raw, want := range map[string]LogLevel{"debug": LogLevelDebug, " INFO ": LogLevelInfo, "warning": LogLevelWarn, "error": LogLevelError} {
		if got, err := ParseLogLevel(raw); err != nil || got != want {
			t.Errorf("ParseLogLevel(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}
	if _, err := ParseLogLevel("trace"); err == nil {
		t.Error("ParseLogLevel(trace) succeeded")
	}
}

func TestLogLevelFromSlog(t *testing.T) {
	for raw, want := range map[slog.Level]LogLevel{
		slog.LevelDebug:     LogLevelDebug,
		slog.LevelInfo:      LogLevelInfo,
		slog.LevelWarn:      LogLevelWarn,
		slog.LevelError:     LogLevelError,
		slog.LevelError + 4: LogLevelError,
	} {
		if got := LogLevelFromSlog(raw); got != want {
			t.Errorf("LogLevelFromSlog(%v) = %q, want %q", raw, got, want)
		}
	}
}
