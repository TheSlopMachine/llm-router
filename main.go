package main

import (
	"github.com/TheSlopMachine/lifecycle"

	"github.com/TheSlopMachine/llm-router/cmd"
)

// Build stamp, set by -ldflags in scripts/shared/release.go.
var (
	Version   = "dev"
	GitCommit = "unknown"
	BuildTime = "unknown"
)

func main() {
	cmd.Program(lifecycle.Build{Version: Version, Commit: GitCommit, Time: BuildTime}).Execute()
}
