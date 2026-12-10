package main

import (
	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// initagents links .claude/skills -> ../.agents/skills without Bun or network access.
func main() {
	root, rootError := shared.RootDir()
	if rootError != nil {
		shared.Failf("%v", rootError)
	}
	if linkError := shared.EnsureClaudeSkillsLink(root); linkError != nil {
		shared.Failf("%v", linkError)
	}
	shared.OKf("Agent skills linked")
}
