package shared

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeExecPathEmpty(t *testing.T) {
	if got := NormalizeExecPath(""); got != "" {
		t.Fatalf("empty input yields empty output, got %q", got)
	}
}

func TestSameExecutableLegacy(t *testing.T) {
	if !SameExecutable("C:\\anything.exe", "") {
		t.Fatal("empty expected path preserves legacy match")
	}
	if SameExecutable("", "C:\\anything.exe") {
		t.Fatal("empty actual path never matches")
	}
}

func TestSameExecutableSeparators(t *testing.T) {
	firstPath := `C:\Temp\llm-router-dev-backend.exe`
	secondPath := "C:/Temp/llm-router-dev-backend.exe"
	if !SameExecutable(firstPath, secondPath) {
		t.Fatalf("%q matches %q after normalization", firstPath, secondPath)
	}
	if SameExecutable(firstPath, `C:\Temp\other.exe`) {
		t.Fatal("different binaries never match")
	}
}

func TestAliveMatchesInvalidPID(t *testing.T) {
	if AliveMatches(0, "") {
		t.Fatal("PID 0 is never alive")
	}
	if AliveMatches(-1, "") {
		t.Fatal("negative PID is never alive")
	}
	if AliveMatches(0, `C:\Temp\llm-router-dev-backend.exe`) {
		t.Fatal("PID 0 with expected path is never alive")
	}
}

func TestAliveMatchesCurrentProcess(t *testing.T) {
	pid := os.Getpid()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("executable path unavailable: %v", err)
	}
	if !AliveMatches(pid, exe) {
		t.Fatalf("current process %d matches %q", pid, exe)
	}
	if AliveMatches(pid, filepath.Join(filepath.Dir(exe), "definitely-not-this-binary.exe")) {
		t.Fatal("current process never matches a different path")
	}
}

func TestPidFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frontend.pid")
	want := Frontend{PID: 22, Path: `C:\bun.exe`, VitePort: 38080}
	if err := WritePidFile(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPidFile(path)
	if err != nil || *got != want {
		t.Fatalf("ReadPidFile = %+v, %v, want %+v", got, err, want)
	}
	if err := os.WriteFile(path, []byte("1234\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPidFile(path); err == nil {
		t.Fatal("ReadPidFile accepted a file that is not JSON")
	}
}

func TestBackendEnvironmentDropsPlainSettings(t *testing.T) {
	t.Setenv("PORT", "38080")
	t.Setenv("LLM_ROUTER_LOG_LEVEL", "error")
	environment := BackendEnvironment(map[string]string{"PORT": DevBackendPort})
	joined := "\n" + strings.Join(environment, "\n") + "\n"
	for _, entry := range []string{"\nLLM_ROUTER_PORT=" + DevBackendPort + "\n", "\nLLM_ROUTER_PROFILE=development\n"} {
		if !strings.Contains(joined, entry) {
			t.Errorf("environment lacks %q", strings.TrimSpace(entry))
		}
	}
	for _, entry := range []string{"\nPORT=", "\nLLM_ROUTER_LOG_LEVEL="} {
		if strings.Contains(joined, entry) {
			t.Errorf("environment keeps %q", strings.TrimSpace(entry))
		}
	}
}

func TestForceKillTargetsSkipsMismatch(t *testing.T) {
	pid := os.Getpid()
	if err := ForceKillTargets("nonexistent-pidfile", KillTarget{
		PID:          pid,
		ExpectedPath: filepath.Join(os.TempDir(), "definitely-not-this-binary.exe"),
	}); err != nil {
		t.Fatalf("mismatched target never reaches kill, got %v", err)
	}
	if err := ForceKillTargets("nonexistent-pidfile"); err != nil {
		t.Fatalf("empty target set returns nil, got %v", err)
	}
}
