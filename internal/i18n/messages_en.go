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

	"plugin.short": "Manage plugins",
	"plugin.long": `Manage plugins. install, list, remove and dev talk to the running
router through its loopback admin listener (LLM_ROUTER_ADMIN_PORT). check,
test, stubs and index need no running router.`,
	"plugin.check.short": "Check plugin files offline",
	"plugin.check.long": `Run the install dry-run of each plugin file without a router: the manifest,
the declarations and the libraries it locks. Libraries come from the
plugin's directory, from llm-router-libraries/ beside it and from the
repositories the router has cached.`,
	"plugin.check.pass":   "ok   %s: %s %s",
	"plugin.check.fail":   "FAIL %s: %s",
	"plugin.check.failed": "%d plugins failed the check",
	"plugin.test.short":   "Run the tests of plugin files",
	"plugin.test.long": `Run <name>.test.lua beside each plugin file, offline: every case gets a
fresh database, HTTP goes to the mocks of the test, and time is frozen.
Libraries come from the plugin's directory and from llm-router-libraries/
beside it. A directory tests every plugin in it that has a test file.`,
	"plugin.test.none":    "%s has no test file",
	"plugin.test.noCases": "%s: no case to run",
	"plugin.test.pass":    "ok   %s: %s (%s)",
	"plugin.test.fail":    "FAIL %s: %s (%s)",
	"plugin.test.summary": "%d passed, %d failed, %d plugins without tests",
	"plugin.test.failed":  "%d cases failed",
	"plugin.flag.run":     "run only the cases whose name contains this text",
	"plugin.stubs.short":  "Write LuaLS type stubs of the plugin API",
	"plugin.stubs.long": `Write one definition file per module, plus types.lua, into the directory.
Add the directory to workspace.library of the Lua language server, and the
editor completes and checks plugin code. Run it again after a router update.`,
	"plugin.stubs.written": "%d files written to %s",
	"plugin.index.short":   "Write the index.json of a plugin repository",
	"plugin.index.long": `Write llm-router-plugins/index.json of a repository checkout from the
plugins in llm-router-plugins/ and the libraries in llm-router-libraries/.
Every file must have a valid manifest, and every library range a plugin
declares must match a library in the repository. Plugins of the current
index keep their order.`,
	"plugin.index.title":      "the index needs a title: pass --title",
	"plugin.index.written":    "%s written",
	"plugin.flag.title":       "repository title (default: the current one)",
	"plugin.flag.description": "repository description (default: the current one)",
	"plugin.install.short":    "Install plugin files or every plugin of a directory",
	"plugin.install.long": `Install plugin files. A directory installs every .lua file in it except
tests. A plugin with the same id is replaced in place and keeps its storage,
providers and credentials. A file is skipped only when its id, source and
locked libraries match what is installed.

Each install shows the hosts, Docker images and libraries to approve and
asks for confirmation. --yes approves without asking. A version older than
the installed one needs --force.`,
	"plugin.remove.short": "Remove an installed plugin",
	"plugin.remove.long": `Remove a plugin with its providers, credentials, storage and containers.
The command asks for confirmation first.`,
	"plugin.remove.effect":  "%s %s: this removes its providers (%s), their credentials, storage and containers",
	"plugin.remove.confirm": "Remove? [y/N] ",
	"plugin.removed":        "%s removed",
	"plugin.notInstalled":   "plugin %s is not installed",
	"plugin.dev.short":      "Reinstall a plugin on every save",
	"plugin.dev.long": `Install a plugin file, reinstall it whenever the file or one of its local
libraries is saved, and show the plugin's logs. When a check fails, the
router keeps the last good version. Approval is needed the first time and
when the permissions change.`,
	"plugin.dev.watching":       "watching %s, press Ctrl+C to stop",
	"plugin.dev.failed":         "FAIL %s: %s",
	"plugin.dev.directory":      "%s is a directory: name one plugin file",
	"plugin.list.short":         "List installed plugins",
	"plugin.flag.yes":           "approve permissions without asking",
	"plugin.flag.force":         "allow installing an older version",
	"plugin.flag.json":          "print one JSON object per line",
	"plugin.noAdmin":            "the admin listener is off: set LLM_ROUTER_ADMIN_PORT and restart the router",
	"plugin.notRunning":         "the router does not answer at %s: start it first",
	"plugin.emptyDirectory":     "no plugin files in %s",
	"plugin.current":            "%s %s already current",
	"plugin.installed":          "%s %s installed",
	"plugin.skipped":            "%s skipped",
	"plugin.summary":            "%d installed, %d already current",
	"plugin.downgrade":          "%s: installed %s is newer than %s; pass --force to install the older version",
	"plugin.needsYes":           "no terminal to confirm on: pass --yes",
	"plugin.confirm":            "Install? [y/N] ",
	"plugin.approval":           "%s %s (plugin API %s)",
	"plugin.hosts":              "hosts: %s",
	"plugin.unsafe":             "unsafe: may reach any public external host (localhost, LAN, and private networks stay blocked)",
	"plugin.docker":             "docker images: %s",
	"plugin.libraries":          "libraries: %s",
	"plugin.widens":             "this version asks for more than the installed one",
	"plugin.state.active":       "active",
	"plugin.state.disabled":     "disabled",
	"plugin.state.incompatible": "incompatible",
	"logs.followID":             "--follow and --id cannot be combined",
	"logs.limit":                "--limit must be at least 1",
	"logs.openEvents":           "open events",
	"logs.queryEvents":          "query events",

	"key.HOST":                         "listen address",
	"key.PORT":                         "listen port for dashboard, /api and /v1",
	"key.DB_PATH":                      "main database file",
	"key.CACHE_PATH":                   "rebuildable cache database file",
	"key.EVENTS_PATH":                  "events (logs) database file",
	"key.EVENTS_RETENTION_DAYS":        "days to keep events",
	"key.METRICS_RETENTION":            "days to keep daily usage totals, like 730d",
	"key.LOG_LEVEL":                    "debug, info, warn or error",
	"key.LUA_POOL_BUCKET_SIZE":         "idle Lua states kept per plugin, 0 disables the pool",
	"key.LUA_STATE_MEMORY_LIMIT":       "live heap limit of one Lua state",
	"key.LUA_STATE_RETAINED_LIMIT":     "most memory a Lua state keeps between calls",
	"key.LUA_PLUGIN_IDLE_MEMORY_LIMIT": "most memory the idle Lua states of one plugin keep",
	"key.LUA_STATE_IDLE_TIMEOUT":       "idle Lua states unused this long are closed",
	"key.CREDENTIALS_KEY_FILE":         "credential encryption key file, created on first start",
	"key.CREDENTIALS_KEY":              "credential encryption key in base64, instead of the key file",
	"key.ADMIN_PORT":                   "port of the loopback admin listener without authentication; empty disables it",
	"key.DEV_UI_REDIRECT":              "origin of the dev frontend that the dashboard redirects to",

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
