// Package config owns the settings of llm-router: the typed keys, the
// migrations of old configuration files and the Config the server runs
// with. The lifecycle framework resolves the values; this package gives
// them meaning.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/TheSlopMachine/lifecycle/configuration"
	"github.com/TheSlopMachine/lifecycle/directories"
)

// AdminHost pins the admin listener to loopback regardless of HOST.
// The loopback bind is the only protection on an authentication-free
// listener, so it is hardcoded, never configured.
const AdminHost = "127.0.0.1"

// LogLevel bounds log verbosity for stderr display and events
// persistence.
type LogLevel string

const (
	LogLevelDebug LogLevel = "debug"
	LogLevelInfo  LogLevel = "info"
	LogLevelWarn  LogLevel = "warn"
	LogLevelError LogLevel = "error"
)

// ParseLogLevel reads a level name. "warning" reads as warn.
func ParseLogLevel(raw string) (LogLevel, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(raw)); normalized {
	case "debug", "info", "warn", "error":
		return LogLevel(normalized), nil
	case "warning":
		return LogLevelWarn, nil
	}
	return "", fmt.Errorf("%q is not one of debug, info, warn, error", raw)
}

// SlogLevel returns the slog.Level for this LogLevel.
func (level LogLevel) SlogLevel() slog.Level {
	switch level {
	case LogLevelDebug:
		return slog.LevelDebug
	case LogLevelWarn:
		return slog.LevelWarn
	case LogLevelError:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Schema lists the settings of llm-router.
var Schema = configuration.NewSchema()

// Settings of llm-router, in the order `config list` shows them.
var (
	Host = configuration.Add(Schema, configuration.Host("HOST", "localhost",
		configuration.Description("key.HOST")))
	Port = configuration.Add(Schema, configuration.Port("PORT", 8080,
		configuration.Description("key.PORT")))
	DatabasePath = configuration.Add(Schema, configuration.Path("DB_PATH", directories.Data, "llm-router.sqlite3",
		configuration.Description("key.DB_PATH")))
	CachePath = configuration.Add(Schema, configuration.Path("CACHE_PATH", directories.Cache, "llm-router.cache.sqlite3",
		configuration.Description("key.CACHE_PATH")))
	EventsPath = configuration.Add(Schema, configuration.Path("EVENTS_PATH", directories.State, "llm-router.events.sqlite3",
		configuration.Description("key.EVENTS_PATH")))
	EventsRetentionDays = configuration.Add(Schema, configuration.Integer("EVENTS_RETENTION_DAYS", 3, 1, 36500,
		configuration.Description("key.EVENTS_RETENTION_DAYS")))
	Level = configuration.Add(Schema, configuration.New("LOG_LEVEL", LogLevelInfo, ParseLogLevel,
		func(level LogLevel) string { return string(level) },
		configuration.Description("key.LOG_LEVEL")))
	LuaPoolBucketSize = configuration.Add(Schema, configuration.Integer("LUA_POOL_BUCKET_SIZE", 16, 0, 1<<16,
		configuration.Description("key.LUA_POOL_BUCKET_SIZE")))
	CredentialsKeyFile = configuration.Add(Schema, configuration.Path("CREDENTIALS_KEY_FILE", directories.Configuration, "credentials.key",
		configuration.Description("key.CREDENTIALS_KEY_FILE")))
	CredentialsKey = configuration.Add(Schema, configuration.Text("CREDENTIALS_KEY", "",
		configuration.Description("key.CREDENTIALS_KEY"), configuration.EnvironmentOnly(), configuration.Secret(), configuration.Optional()))
	AdminPort = configuration.Add(Schema, configuration.Port("ADMIN_PORT", 0,
		configuration.Description("key.ADMIN_PORT"), configuration.EnvironmentOnly(), configuration.Optional()))
	DevUIRedirect = configuration.Add(Schema, configuration.Text("DEV_UI_REDIRECT", "",
		configuration.Description("key.DEV_UI_REDIRECT"), configuration.EnvironmentOnly(), configuration.Optional()))
)

// Migrations carry old configuration files to the current shape. A
// released migration is frozen.
var Migrations = []configuration.Migration{
	{Version: 1, Summary: "Drop the WEB_PORT, API_PORT and NO_AUTH keys of the split listeners", Steps: []configuration.Step{
		configuration.Remove("WEB_PORT"),
		configuration.Remove("API_PORT"),
		configuration.Remove("NO_AUTH"),
	}},
	{Version: 2, Summary: "Prefix every key with LLM_ROUTER_", Steps: []configuration.Step{
		configuration.AddPrefix(),
	}},
}

// Errors of the cross-key checks. Match with errors.Is.
var (
	ErrSamePath      = errors.New("database, cache and events paths must differ")
	ErrAdminPortUsed = errors.New("the admin port must differ from the public port")
)

func init() {
	Schema.Check(func(values configuration.Values) error {
		paths := []string{DatabasePath.From(values), CachePath.From(values), EventsPath.From(values)}
		for first := range paths {
			for second := first + 1; second < len(paths); second++ {
				if samePath(paths[first], paths[second]) {
					return ErrSamePath
				}
			}
		}
		return nil
	})
	Schema.Check(func(values configuration.Values) error {
		if admin := AdminPort.From(values); admin != 0 && admin == Port.From(values) {
			return fmt.Errorf("%w: both are %s", ErrAdminPortUsed, admin)
		}
		return nil
	})
}

// Config is the runtime configuration of the server.
type Config struct {
	// Addr is the address the single HTTP server binds to. Dashboard SPA,
	// dashboard JSON API (/api) and OpenAI-compatible API (/v1) share it.
	Addr string
	// DBPath is the main SQLite database file.
	DBPath string
	// CachePath holds rebuildable state only: deleting it while stopped
	// never loses configuration, and startup recreates it empty.
	CachePath string
	// EventsPath holds operator telemetry only: deleting it while stopped
	// loses log history and nothing else.
	EventsPath string
	// EventsRetentionDays bounds event history. Pruning deletes rows older
	// than this many days on startup and hourly.
	EventsRetentionDays int
	// LogLevel bounds operator telemetry: events below this severity are
	// neither rendered nor persisted.
	LogLevel LogLevel
	// AdminAddr is the address of the optional admin listener, always
	// loopback. It serves the same JSON API without authentication. Empty
	// disables it.
	AdminAddr string
	// DevUIRedirect, when set, is the origin that the dashboard redirects
	// browser navigations to instead of serving its embedded SPA. `make
	// start` sets it to the vite server.
	DevUIRedirect string
	// LuaPoolBucketSize caps idle Lua states stored per plugin bucket.
	// Zero disables pooling.
	LuaPoolBucketSize int
	// CredentialsKey is the base64 AES-256 key encrypting stored credential
	// data. Empty falls back to CredentialsKeyFile.
	CredentialsKey string
	// CredentialsKeyFile holds the key when CredentialsKey is empty. A
	// missing file is created with a fresh random key on first start.
	CredentialsKeyFile string
	// Version is the build version shown in the dashboard.
	Version string
}

// FromValues builds the Config of resolved values and creates the missing
// parents of the default database files.
func FromValues(values configuration.Values, layout directories.Layout) (*Config, error) {
	result := &Config{
		Addr:                configuration.JoinHostPort(Host.From(values), Port.From(values)),
		DBPath:              DatabasePath.From(values),
		CachePath:           CachePath.From(values),
		EventsPath:          EventsPath.From(values),
		EventsRetentionDays: EventsRetentionDays.From(values),
		LogLevel:            Level.From(values),
		DevUIRedirect:       DevUIRedirect.From(values),
		LuaPoolBucketSize:   LuaPoolBucketSize.From(values),
		CredentialsKey:      CredentialsKey.From(values),
		CredentialsKeyFile:  CredentialsKeyFile.From(values),
	}
	if admin := AdminPort.From(values); admin != 0 {
		result.AdminAddr = configuration.JoinHostPort(AdminHost, admin)
	}
	for _, path := range []string{result.DBPath, result.CachePath, result.EventsPath} {
		if err := layout.EnsureParentDirectory(path); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// LockPath returns the instance lock of a database: one server per
// database.
func LockPath(values configuration.Values) string {
	return DatabasePath.From(values) + ".lock"
}

func samePath(first, second string) bool {
	return strings.EqualFold(filepath.Clean(first), filepath.Clean(second))
}
