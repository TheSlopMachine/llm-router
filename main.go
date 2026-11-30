package main

import (
	"github.com/TheSlopMachine/lifecycle"
	"github.com/TheSlopMachine/lifecycle/version"

	"github.com/TheSlopMachine/llm-router/cmd"
)

// Build stamp, set by -ldflags in scripts/shared/release.go.
var (
	Version   = "dev"
	GitCommit = "unknown"
	BuildTime = "unknown"
)

func main() {
	display := Version
	if parsed, err := version.Parse(Version); err == nil {
		display = parsed.String()
	}
	lifecycle.Execute(cmd.Program(lifecycle.Build{Version: display, Commit: GitCommit, Time: BuildTime}))
}
