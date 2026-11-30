package shared

import (
	"github.com/TheSlopMachine/lifecycle/directories"
)

// ProgramName is the name the lifecycle framework derives every directory,
// variable and service name from.
const ProgramName = "llm-router"

// DevelopmentLayout is the directory layout of the dev stack: the user's
// XDG directories with the development profile, as a development build of
// llm-router resolves them.
var DevelopmentLayout = directories.Layout{
	Name:    ProgramName,
	Scope:   directories.ScopeUser,
	Profile: directories.ProfileDevelopment,
}

// StateDirectory returns the dev state directory. Failure stops the helper
// process.
func StateDirectory() string {
	directory, err := DevelopmentLayout.Directory(directories.State)
	if err != nil {
		Failf("resolve the state directory: %v", err)
	}
	return directory
}

// ExpandPath resolves a leading tilde and environment references, like
// the server does.
func ExpandPath(path string) (string, error) {
	return directories.ExpandPath(path)
}

// GetenvPath returns the expanded value of name, or the expanded fallback
// when unset or blank. Expansion failures stop the helper process.
func GetenvPath(name, fallback string) string {
	expandedValue, err := directories.ExpandPath(Getenv(name, fallback))
	if err != nil {
		Failf("invalid %s: %v", name, err)
	}
	return expandedValue
}
