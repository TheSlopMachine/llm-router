package updater

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"testing"
)

func lookPathOf(installed ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		for _, candidate := range installed {
			if candidate == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", exec.ErrNotFound
	}
}

func TestManagerNamedKnowsEveryMarker(t *testing.T) {
	cases := []struct {
		marker, line               string
		privileged, replacesActive bool
	}{
		{"Scoop", "scoop update && scoop update llm-router", false, false},
		{"Homebrew", "brew upgrade theslopmachine/packages/llm-router", false, true},
		{"APT", "apt-get update && apt-get install --only-upgrade llm-router", true, true},
		{"APK", "apk update && apk upgrade llm-router", true, true},
		{"pkg", "pkg update && pkg upgrade llm-router", true, true},
	}
	for _, testCase := range cases {
		manager, err := managerNamed(testCase.marker, lookPathOf())
		if err != nil {
			t.Fatalf("managerNamed(%q): %v", testCase.marker, err)
		}
		if manager.Name != testCase.marker || manager.CommandLine() != testCase.line ||
			manager.Privileged != testCase.privileged || manager.ReplacesRunning != testCase.replacesActive {
			t.Errorf("managerNamed(%q) = %+v, want line %q", testCase.marker, manager, testCase.line)
		}
	}
}

func TestManagerNamedNixHasNoCommands(t *testing.T) {
	manager, err := managerNamed("Nix", lookPathOf())
	if err != nil || len(manager.Commands) != 0 {
		t.Errorf("managerNamed(Nix) = %+v, %v, want no commands", manager, err)
	}
}

func TestManagerNamedPicksDnfBeforeZypper(t *testing.T) {
	manager, err := managerNamed("DNF or Zypper", lookPathOf("zypper", "dnf"))
	if err != nil || manager.CommandLine() != "dnf upgrade --refresh llm-router" {
		t.Errorf("with both = %+v, %v, want dnf", manager, err)
	}
	manager, err = managerNamed("DNF or Zypper", lookPathOf("zypper"))
	if err != nil || manager.CommandLine() != "zypper refresh && zypper update llm-router" {
		t.Errorf("with zypper only = %+v, %v, want zypper", manager, err)
	}
	if _, err := managerNamed("DNF or Zypper", lookPathOf()); err == nil {
		t.Error("managerNamed without dnf and zypper succeeded")
	}
}

func TestManagerNamedRejectsUnknownMarker(t *testing.T) {
	if _, err := managerNamed("Chocolatey", lookPathOf()); err == nil {
		t.Error("managerNamed accepted an unknown package manager")
	}
}

func TestUpgradeRunsCommandsInOrderBehindElevation(t *testing.T) {
	manager := Manager{Commands: [][]string{{"apt-get", "update"}, {"apt-get", "install", "llm-router"}}}
	var ran [][]string
	err := manager.upgrade(context.Background(), []string{"sudo"}, func(_ context.Context, command []string) error {
		ran = append(ran, command)
		return nil
	})
	want := [][]string{{"sudo", "apt-get", "update"}, {"sudo", "apt-get", "install", "llm-router"}}
	if err != nil || !reflect.DeepEqual(ran, want) {
		t.Errorf("ran %v, %v, want %v", ran, err, want)
	}
}

func TestUpgradeStopsAtFirstFailure(t *testing.T) {
	manager := Manager{Commands: [][]string{{"first"}, {"second"}}}
	failure := errors.New("exit status 100")
	calls := 0
	err := manager.upgrade(context.Background(), nil, func(context.Context, []string) error {
		calls++
		return failure
	})
	if !errors.Is(err, failure) || calls != 1 {
		t.Errorf("upgrade = %v after %d calls, want the failure after 1", err, calls)
	}
}

func TestElevationToolPrefersSudo(t *testing.T) {
	tool, err := elevationTool(lookPathOf("doas", "sudo"))
	if err != nil || !reflect.DeepEqual(tool, []string{"sudo"}) {
		t.Errorf("elevationTool = %v, %v, want sudo", tool, err)
	}
	tool, err = elevationTool(lookPathOf("doas"))
	if err != nil || !reflect.DeepEqual(tool, []string{"doas"}) {
		t.Errorf("elevationTool = %v, %v, want doas", tool, err)
	}
	if _, err := elevationTool(lookPathOf()); err == nil {
		t.Error("elevationTool without sudo and doas succeeded")
	}
}
