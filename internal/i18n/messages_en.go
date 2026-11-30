package i18n

var english = map[string]string{
	"root.short": "llm-router - minimalist LLM routing gateway",

	"serve.initFailed":     "init server",
	"serve.passwordNotSet": "dashboard password is not set; run: llm-router passwd",

	"status.label.dashboard": "dashboard",
	"status.value.answering": "answering",
	"status.value.silent":    "not answering",

	"logs.short": "Print server events",
	"logs.long": `Print the events the server persisted. The command reads the events
database directly, so the server does not need to run, and it works from any
terminal.

--severity is a minimum: debug, info, warn, error or fatal. The server
persists only events at or above its LLM_ROUTER_LOG_LEVEL, so
"--severity debug" shows nothing below that level.

--subsystem narrows to one part of the server, for example providers,
virtual_models, plugins, plugin_repos, tokens, credentials, proxy or
docker. --filter and --exclude match any other event key exactly:
"--filter code=rate_limit" matches the value, "--filter token_id" matches
events that carry the key. Both repeat. Keys are listed in docs/EVENT-KEYS.md.

--from and --to take an RFC 3339 timestamp or an age: 30m, 6h, 2d.`,
	"logs.flag.subsystem": "only events of this subsystem",
	"logs.flag.severity":  "minimum severity: debug, info, warn, error, fatal",
	"logs.flag.filter":    "only events with key[=value]; repeatable",
	"logs.flag.exclude":   "skip events with key[=value]; repeatable",
	"logs.flag.id":        "print one event by id",
	"logs.flag.from":      "only events since RFC 3339 time or age (30m, 6h, 2d)",
	"logs.flag.to":        "only events until RFC 3339 time or age",
	"logs.flag.limit":     "newest events to print",
	"logs.flag.follow":    "keep waiting for new events",
	"logs.flag.json":      "print one JSON object per line",
	"logs.reading":        "reading %s",
	"logs.noDatabase":     "no events database at %s: the server has not run yet",
	"logs.followID":       "--follow and --id cannot be combined",
	"logs.limit":          "--limit must be at least 1",
	"logs.openEvents":     "open events",
	"logs.queryEvents":    "query events",

	"key.HOST":                  "listen address",
	"key.PORT":                  "listen port for dashboard, /api and /v1",
	"key.DB_PATH":               "main database file",
	"key.CACHE_PATH":            "rebuildable cache database file",
	"key.EVENTS_PATH":           "events (logs) database file",
	"key.EVENTS_RETENTION_DAYS": "days to keep events",
	"key.LOG_LEVEL":             "debug, info, warn or error",
	"key.LUA_POOL_BUCKET_SIZE":  "idle Lua states kept per plugin, 0 disables the pool",
	"key.CREDENTIALS_KEY_FILE":  "credential encryption key file, created on first start",
	"key.CREDENTIALS_KEY":       "credential encryption key in base64, instead of the key file",
	"key.ADMIN_PORT":            "port of the loopback admin listener without authentication; empty disables it",
	"key.DEV_UI_REDIRECT":       "origin of the dev frontend that the dashboard redirects to",

	"password.short": "Set the dashboard password",
	"password.long": `Set the dashboard password. The server does not start without it.

Without a source flag the command asks for the password twice on a terminal.
The change applies at once, no restart needed.

--if-absent leaves an existing password untouched. Use it in container
entrypoints: the password from a secret is only the first value, so a
password changed in the dashboard survives restarts. A password in
--password is visible in the process list and the shell history; prefer
--password-stdin.`,
	"password.flag.stdin":     "read the password from stdin",
	"password.flag.value":     "password as an argument (visible in ps and shell history)",
	"password.flag.generate":  "generate a random password and print it to stdout",
	"password.flag.ifAbsent":  "do nothing when the password is already set",
	"password.empty":          "--password must not be empty",
	"password.check":          "check dashboard password",
	"password.alreadySet":     "dashboard password is already set",
	"password.setFailed":      "set dashboard password",
	"password.created":        "dashboard password set",
	"password.updated":        "dashboard password updated",
	"password.warnArgument":   "warning: a password in the command line is visible in the process list and the shell history",
	"password.noSource":       "no password source: use --password-stdin or --generate, or run in a terminal",
	"password.prompt.new":     "New password: ",
	"password.prompt.repeat":  "Repeat password: ",
	"password.mustNotBeEmpty": "password must not be empty",
	"password.mismatch":       "passwords do not match",
	"password.tooLong":        "password is longer than %d bytes",
	"prompt.readPassword":     "read password",
	"cli.generatePassword":    "generate password",
	"cli.severity":            "invalid severity %q: want debug, info, warn, error or fatal",
	"cli.time":                "invalid time %q: want RFC 3339 (2026-10-21T09:00:00Z) or an age like 30m, 6h, 2d",
	"cli.filter":              "invalid filter %q: want key or key=value",

	"update.backup": "back up %s",
	"update.copy":   "database copy: %s",
}
