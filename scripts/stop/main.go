package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

const (
	gracePeriod        = 3 * time.Second
	forceConfirmPeriod = 2 * time.Second
	pollInterval       = 200 * time.Millisecond
)

// stop stops the dev backend through `llm-router daemon stop`, which
// waits for a graceful exit on every OS, then the frontend (vite).
func main() {
	pidFile := shared.GetenvPath("PID_FILE", shared.DefaultPidFile())
	backendOnly := false
	switch scope := strings.TrimSpace(shared.Getenv("SCOPE", "all")); scope {
	case "", "all":
	case "backend":
		backendOnly = true
	default:
		shared.Failf("invalid SCOPE %q: want all or backend", scope)
	}
	root, err := shared.RootDir()
	if err != nil {
		shared.Failf("%v", err)
	}

	params := shared.RecordedStartParams(pidFile)
	if _, err := os.Stat(shared.DevelopmentBinary()); err == nil {
		shared.Stepf("Stopping backend...")
		if code, err := shared.RunBackend(root, params.Settings(params.Port), "daemon", "stop"); err != nil || code != 0 {
			shared.Failf("stop backend: exit %d, %v", code, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		shared.Failf("inspect %s: %v", shared.DevelopmentBinary(), err)
	} else {
		fmt.Println("[>] Backend never started from this checkout")
	}
	if backendOnly {
		fmt.Println("[OK] Stopped (backend only, frontend kept)")
		return
	}
	stopFrontend(pidFile)
}

// stopFrontend ends vite and its node children, then removes the pidfile.
func stopFrontend(pidFile string) {
	frontend, err := shared.ReadPidFile(pidFile)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("[OK] Stopped (no frontend pidfile)")
		return
	}
	if err != nil {
		shared.Failf("%v", err)
	}
	alive := func() bool { return shared.AliveMatches(frontend.PID, frontend.Path) }
	waitUntilDead := func(deadline time.Time) bool {
		for time.Now().Before(deadline) {
			if !alive() {
				return true
			}
			time.Sleep(pollInterval)
		}
		return !alive()
	}
	if alive() {
		fmt.Printf("[>] Stopping frontend PID %d...\n", frontend.PID)
		// Windows has no graceful signal for vite: the force path ends the
		// job object with its node children.
		graceful := runtime.GOOS != "windows"
		if graceful {
			if err := shared.Terminate(frontend.PID); err != nil {
				fmt.Printf("[>] Graceful signal to frontend PID %d failed: %v\n", frontend.PID, err)
				graceful = false
			}
		}
		if !graceful || !waitUntilDead(time.Now().Add(gracePeriod)) {
			if err := shared.ForceKillTargets(pidFile, shared.KillTarget{PID: frontend.PID, ExpectedPath: frontend.Path}); err != nil {
				fmt.Printf("[>] force-kill error: %v\n", err)
			}
			if !waitUntilDead(time.Now().Add(forceConfirmPeriod)) {
				shared.Failf("frontend PID %d still runs after forced shutdown (pidfile kept at %s)", frontend.PID, pidFile)
			}
		}
	}
	if err := os.Remove(pidFile); err != nil {
		shared.Failf("remove %s: %v", pidFile, err)
	}
	fmt.Println("[OK] Stopped")
}
