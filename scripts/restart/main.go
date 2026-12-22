package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// restart builds the backend first, so a build error leaves the running
// stack alone, then stops and starts it with the variables of the last
// start. Variables set on this command line win over the recorded ones.
func main() {
	pidFile := shared.GetenvPath("PID_FILE", shared.DefaultPidFile())
	if parameters, err := shared.ReadStartParams(pidFile); err == nil {
		overlay("DB_PATH", parameters.DatabasePath, "")
		overlay("CACHE_PATH", parameters.CachePath, "")
		overlay("EVENTS_PATH", parameters.EventsPath, "")
		overlay("CONFIGURATION_FILE", parameters.ConfigurationFile, "")
		overlay("HOST", parameters.Host, "localhost")
		overlay("PORT", parameters.Port, "38080")
		overlay("ADMIN_PORT", parameters.AdminPort, shared.DevAdminPort)
		overlay("LOG_LEVEL", parameters.LogLevel, "info")
		overlay("EVENTS_RETENTION_DAYS", parameters.EventsRetentionDays, "")
		for name, value := range parameters.Lua {
			overlay(name, value, "")
		}
	}

	root, err := shared.RootDir()
	if err != nil {
		shared.Failf("%v", err)
	}
	shared.Stepf("Building backend...")
	if err := shared.BuildBackend(root); err != nil {
		shared.Failf("%v", err)
	}
	scriptsDirectory := filepath.Join(root, "scripts")
	run(scriptsDirectory, "stop")
	run(scriptsDirectory, "start")
}

// overlay applies a recorded value unless the variable carries another
// value than its make default.
func overlay(key, recorded, builtinDefault string) {
	if recorded == "" {
		return
	}
	current := strings.TrimSpace(os.Getenv(key))
	if current == "" || current == builtinDefault {
		if err := os.Setenv(key, recorded); err != nil {
			shared.Failf("set %s: %v", key, err)
		}
	}
}

func run(directory, target string) {
	command := exec.Command("go", "run", "./"+target)
	command.Dir = directory
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	if err := command.Run(); err != nil {
		shared.Failf("%s: %v", target, err)
	}
}
