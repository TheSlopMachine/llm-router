package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// start builds the dev backend, runs it through `llm-router daemon start`
// and starts the frontend (vite). Configuration comes from the make
// variables only.
func main() {
	params := shared.StartParamsFromEnvironment()
	pidFile := shared.GetenvPath("PID_FILE", shared.DefaultPidFile())

	// SCOPE selects the start set: all (default) or backend only. The
	// backend-only path rebuilds and restarts the backend while a live
	// frontend keeps serving (vite hot-reloads the SPA itself).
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

	var kept *shared.Frontend
	if recorded, err := shared.ReadPidFile(pidFile); err == nil && shared.AliveMatches(recorded.PID, recorded.Path) {
		if !backendOnly {
			shared.Failf("already running (see `make status`); run `make stop` or `make restart` first")
		}
		kept = recorded
	}
	// The backend redirects to the running vite instance when one is kept,
	// not to a possibly different PORT value.
	vitePort := params.Port
	if kept != nil {
		vitePort = strconv.Itoa(kept.VitePort)
	}
	settings := params.Settings(vitePort)
	if running, err := shared.BackendRunning(root, settings); err != nil {
		shared.Failf("%v", err)
	} else if running {
		shared.Failf("the backend already runs (see `make status`); run `make stop` or `make restart` first")
	}

	// Fail fast when a port is held by another process. The bind at
	// startup stays the source of truth. The vite port stays out of the
	// backend-only check: the kept frontend holds it.
	if params.Port == shared.DevBackendPort {
		shared.Failf("PORT %s collides with the fixed dev backend port %s", params.Port, shared.DevBackendPort)
	}
	ports := []string{shared.DevBackendPort}
	if !backendOnly {
		ports = append(ports, params.Port)
	}
	if params.AdminPort != "" {
		if params.AdminPort == params.Port || params.AdminPort == shared.DevBackendPort {
			shared.Failf("ADMIN_PORT %s collides with the dev ports", params.AdminPort)
		}
		ports = append(ports, params.AdminPort)
	}
	for _, port := range ports {
		number, err := strconv.Atoi(port)
		if err != nil {
			shared.Failf("invalid port %q", port)
		}
		if free, holder := shared.PortStatus(number); !free {
			shared.Failf("port %d already in use by %s", number, holder)
		}
	}

	frontendLog := shared.DefaultFrontendLog()
	for _, path := range []string{pidFile, frontendLog} {
		if err := shared.DevelopmentLayout.EnsureParentDirectory(path); err != nil {
			shared.Failf("%v", err)
		}
	}
	if err := shared.EnsureEmbedStub(root, params.Host, vitePort); err != nil {
		shared.Failf("%v", err)
	}
	if err := shared.EnsureGatewayPayload(root, false); err != nil {
		shared.Failf("%v", err)
	}
	if err := shared.EnsureRankingSnapshot(root, false); err != nil {
		shared.Failf("%v", err)
	}

	shared.Stepf("Building backend...")
	if err := shared.BuildBackend(root); err != nil {
		shared.Failf("%v", err)
	}

	// The server refuses to start without a dashboard password. A fresh dev
	// database gets a generated one, printed once; later starts keep it.
	generated, code, err := shared.BackendOutput(root, settings, "passwd", "--generate", "--if-absent")
	if err != nil || code != 0 {
		shared.Failf("set dashboard password: exit %d, %v", code, err)
	}
	if password := strings.TrimSpace(generated); password != "" {
		shared.Stepf("Dashboard password: %s", password)
	}

	shared.Stepf("Starting backend...")
	if code, err := shared.RunBackend(root, settings, "daemon", "start"); err != nil || code != 0 {
		shared.Failf("start backend: exit %d, %v", code, err)
	}

	frontend := kept
	if !backendOnly && frontend == nil {
		shared.Stepf("Starting frontend (vite)...")
		frontend = startFrontend(root, params, frontendLog)
		if frontend == nil {
			if code, err := shared.RunBackend(root, settings, "daemon", "stop"); err != nil || code != 0 {
				fmt.Fprintf(os.Stderr, "[WARN] stop backend: exit %d, %v\n", code, err)
			}
			shared.Failf("frontend did not start; see %s", frontendLog)
		}
		if err := shared.WritePidFile(pidFile, *frontend); err != nil {
			shared.Failf("write pidfile: %v", err)
		}
	}
	params.Port = vitePort
	if err := shared.WriteStartParams(pidFile, params); err != nil {
		shared.Failf("write params file: %v", err)
	}

	if frontend != nil {
		fmt.Printf("[OK] Backend runs, frontend PID %d\n", frontend.PID)
		fmt.Printf("Dashboard (dev): http://%s:%s\n", params.Host, vitePort)
		fmt.Printf("API: http://%s:%s/v1 (backend direct: http://%s:%s/v1)\n", params.Host, vitePort, params.Host, shared.DevBackendPort)
		if params.AdminPort != "" {
			fmt.Printf("Admin (loopback, no auth): http://127.0.0.1:%s\n", params.AdminPort)
		}
		fmt.Printf("Frontend log: %s\n", frontendLog)
	} else {
		fmt.Println("[OK] Backend runs (backend only)")
		fmt.Printf("API: http://%s:%s/v1\n", params.Host, shared.DevBackendPort)
		if params.AdminPort != "" {
			fmt.Printf("Admin (loopback, no auth): http://127.0.0.1:%s\n", params.AdminPort)
		}
	}
}

// startFrontend spawns vite detached and returns its record, or nil when
// it did not start.
func startFrontend(root string, params shared.StartParams, frontendLog string) *shared.Frontend {
	// A broken ::1 stack binds an unreachable socket when given
	// "localhost" (Node resolves it to ::1 first). Pin IPv4 loopback for
	// the default host only; explicit HOST values pass through untouched.
	// Covers both the listen socket and the vite to backend proxy target.
	viteHost := params.Host
	if viteHost == "localhost" {
		viteHost = "127.0.0.1"
	}
	environment := []string{
		"VITE_BACKEND_HOST=" + viteHost,
		"VITE_BACKEND_PORT=" + shared.DevBackendPort,
	}
	pid, err := shared.SpawnDetachedEnv(filepath.Join(root, "web"), frontendLog, environment, "bun", "run", "dev", "--", "--host", viteHost, "--port", params.Port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] spawn frontend: %v\n", err)
		return nil
	}
	pidFile := shared.GetenvPath("PID_FILE", shared.DefaultPidFile())
	// Group the frontend so a later stop reaches the node children of bun.
	if err := shared.RegisterSession(pidFile, pid); err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] process group registration failed: %v\n", err)
		fmt.Fprintln(os.Stderr, "[WARN] stop falls back to best-effort termination")
	}
	vitePort, err := strconv.Atoi(params.Port)
	if err != nil {
		shared.Failf("invalid PORT %q", params.Port)
	}
	return &shared.Frontend{PID: pid, Path: snapshotPath(pid, resolveBun()), VitePort: vitePort}
}

// snapshotPath records the executable identity for a spawned PID. The live
// process path wins. The fallback covers a query that lands before exec
// completes or without query rights.
func snapshotPath(pid int, fallback string) string {
	if actual := shared.ProcessPath(pid); actual != "unknown" && actual != "" {
		return actual
	}
	return fallback
}

// resolveBun locates the frontend binary for the identity fallback.
func resolveBun() string {
	if resolved, err := exec.LookPath("bun"); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			return absolute
		}
		return resolved
	}
	return ""
}
