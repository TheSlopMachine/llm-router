package shared

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// setHomeDirectory points HOME and USERPROFILE at directory for the test.
func setHomeDirectory(t *testing.T, directory string) {
	t.Helper()
	t.Setenv("HOME", directory)
	t.Setenv("USERPROFILE", directory)
}

func TestReleaseBinaryName(t *testing.T) {
	if got := BinaryName("windows"); got != "llm-router.exe" {
		t.Errorf("windows binary = %q, want llm-router.exe", got)
	}
	for _, targetOS := range []string{"linux", "darwin", "freebsd"} {
		if got := BinaryName(targetOS); got != "llm-router" {
			t.Errorf("%s binary = %q, want llm-router", targetOS, got)
		}
	}
}

func TestReleaseLdflagsContent(t *testing.T) {
	flags := ReleaseLdflags("v1.2.3", "abc123", "2026-10-13T00:00:00Z")
	for _, want := range []string{"-s", "-w", "-buildid=", "main.Version=v1.2.3", "main.GitCommit=abc123", "main.BuildTime=2026-10-13T00:00:00Z"} {
		if !strings.Contains(flags, want) {
			t.Errorf("ldflags = %q, want %q", flags, want)
		}
	}
}

func TestReleaseBuildArgs(t *testing.T) {
	got := ReleaseBuildArgs("-s -w -buildid=", "/tmp/llm-router", ".")
	want := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w -buildid=", "-o", "/tmp/llm-router", "."}
	if !slices.Equal(got, want) {
		t.Fatalf("ReleaseBuildArgs = %v, want %v", got, want)
	}
}

func TestReleaseBuildEnv(t *testing.T) {
	t.Setenv("GOAMD64", "v3")
	t.Setenv("GOARM64", "v8.2")
	t.Setenv("CGO_ENABLED", "1")

	cases := []struct {
		targetOS   string
		targetArch string
		want       []string
	}{
		{
			targetOS:   "linux",
			targetArch: "amd64",
			want:       []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOAMD64=v1"},
		},
		{
			targetOS:   "darwin",
			targetArch: "arm64",
			want:       []string{"GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0", "GOARM64=v8.4"},
		},
		{
			targetOS:   "linux",
			targetArch: "arm64",
			want:       []string{"GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "GOARM64=v8.0"},
		},
		{
			targetOS:   "linux",
			targetArch: "arm",
			want:       []string{"GOOS=linux", "GOARCH=arm", "CGO_ENABLED=0", "GOARM=7"},
		},
		{
			targetOS:   "linux",
			targetArch: "386",
			want:       []string{"GOOS=linux", "GOARCH=386", "CGO_ENABLED=0", "GO386=sse2"},
		},
	}

	for _, testCase := range cases {
		environment := ReleaseBuildEnv(testCase.targetOS, testCase.targetArch)
		for _, expected := range testCase.want {
			if !slices.Contains(environment, expected) {
				t.Errorf("ReleaseBuildEnv(%s, %s) missing %q in %v", testCase.targetOS, testCase.targetArch, expected, environment)
			}
		}
	}
}

func TestReleaseResolveVersionExplicit(t *testing.T) {
	t.Setenv("VERSION", "v9.9.9")
	if got := ResolveVersion(); got != "v9.9.9" {
		t.Errorf("version = %q, want v9.9.9", got)
	}
}

func TestReleaseInstallBinDirectory(t *testing.T) {
	home := t.TempDir()
	setHomeDirectory(t, home)
	directory, err := InstallBinDirectory()
	if err != nil {
		t.Fatalf("InstallBinDirectory: %v", err)
	}
	want := filepath.Join(home, ".local", "bin")
	if directory != want {
		t.Errorf("bin directory = %q, want %q", directory, want)
	}
}

func TestReleaseBinDirectoryInPath(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "bin")
	other := filepath.Join(t.TempDir(), "other")
	separator := string(os.PathListSeparator)
	t.Setenv("PATH", strings.Join([]string{other, directory}, separator))
	if !BinDirectoryInPath(directory) {
		t.Errorf("BinDirectoryInPath(%q) = false, want true", directory)
	}
	t.Setenv("PATH", other)
	if BinDirectoryInPath(directory) {
		t.Errorf("BinDirectoryInPath(%q) = true, want false", directory)
	}
	if BinDirectoryInPath("") {
		t.Error("BinDirectoryInPath(empty) = true, want false")
	}
}

func TestReleasePathSetupHint(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "bin")
	hint := PathSetupHint(directory)
	if !strings.Contains(hint, directory) {
		t.Errorf("hint misses directory:\n%s", hint)
	}
}
