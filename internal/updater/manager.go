package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Manager is the package manager that installed llm-router. Its Name is the
// text that TheSlopMachine/llm-packages writes into the package marker.
type Manager struct {
	Name string
	// Commands upgrade the package, in order. Nix has none: a profile and a
	// NixOS configuration upgrade in different ways.
	Commands [][]string
	// Privileged reports commands that need root.
	Privileged bool
	// ReplacesRunning reports that the manager upgrades a program while it
	// runs. Scoop does not: it skips an app that has a running process, and
	// the update command is one.
	ReplacesRunning bool
}

// managerNamed returns the manager that a package marker names.
// lookPath finds the tool behind an rpm package: DNF or Zypper.
func managerNamed(name string, lookPath func(string) (string, error)) (*Manager, error) {
	installed := func(tool string) bool {
		_, err := lookPath(tool)
		return err == nil
	}
	switch name {
	case "Scoop":
		return &Manager{Name: name, Commands: [][]string{{"scoop", "update"}, {"scoop", "update", binaryFileName}}}, nil
	case "Homebrew":
		return &Manager{Name: name, Commands: [][]string{{"brew", "upgrade", "theslopmachine/packages/" + binaryFileName}}, ReplacesRunning: true}, nil
	case "Nix":
		return &Manager{Name: name}, nil
	case "APT":
		return &Manager{Name: name, Commands: [][]string{{"apt-get", "update"}, {"apt-get", "install", "--only-upgrade", binaryFileName}}, Privileged: true, ReplacesRunning: true}, nil
	case "DNF or Zypper":
		switch {
		case installed("dnf"):
			return &Manager{Name: name, Commands: [][]string{{"dnf", "upgrade", "--refresh", binaryFileName}}, Privileged: true, ReplacesRunning: true}, nil
		case installed("zypper"):
			return &Manager{Name: name, Commands: [][]string{{"zypper", "refresh"}, {"zypper", "update", binaryFileName}}, Privileged: true, ReplacesRunning: true}, nil
		}
		return nil, fmt.Errorf("package manager %q: neither dnf nor zypper is installed", name)
	case "APK":
		return &Manager{Name: name, Commands: [][]string{{"apk", "update"}, {"apk", "upgrade", binaryFileName}}, Privileged: true, ReplacesRunning: true}, nil
	case "pkg":
		return &Manager{Name: name, Commands: [][]string{{"pkg", "update"}, {"pkg", "upgrade", binaryFileName}}, Privileged: true, ReplacesRunning: true}, nil
	}
	return nil, fmt.Errorf("unknown package manager %q", name)
}

// CommandLine renders the commands as one shell line.
func (manager Manager) CommandLine() string {
	lines := make([]string, len(manager.Commands))
	for i, command := range manager.Commands {
		lines[i] = strings.Join(command, " ")
	}
	return strings.Join(lines, " && ")
}

// Upgrade runs the commands with the terminal attached. A privileged
// manager runs through sudo or doas unless the process is root.
func (manager Manager) Upgrade(ctx context.Context) error {
	var elevation []string
	if manager.Privileged && os.Geteuid() != 0 {
		var err error
		if elevation, err = elevationTool(exec.LookPath); err != nil {
			return fmt.Errorf("%w: run as root: %s", err, manager.CommandLine())
		}
	}
	return manager.upgrade(ctx, elevation, runOnTerminal)
}

func (manager Manager) upgrade(ctx context.Context, elevation []string, run func(context.Context, []string) error) error {
	for _, command := range manager.Commands {
		if err := run(ctx, slices.Concat(elevation, command)); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(command, " "), err)
		}
	}
	return nil
}

// elevationTool returns the command that runs another command as root.
func elevationTool(lookPath func(string) (string, error)) ([]string, error) {
	for _, tool := range []string{"sudo", "doas"} {
		if _, err := lookPath(tool); err == nil {
			return []string{tool}, nil
		}
	}
	return nil, errors.New("neither sudo nor doas is installed")
}

func runOnTerminal(ctx context.Context, command []string) error {
	process := exec.CommandContext(ctx, command[0], command[1:]...)
	process.Stdin = os.Stdin
	process.Stdout = os.Stdout
	process.Stderr = os.Stderr
	return process.Run()
}
