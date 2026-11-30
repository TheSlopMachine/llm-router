package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// status prints the backend state from `llm-router daemon status`, the
// frontend process and the dev ports.
func main() {
	pidFile := shared.GetenvPath("PID_FILE", shared.DefaultPidFile())
	root, err := shared.RootDir()
	if err != nil {
		shared.Failf("%v", err)
	}
	params := shared.RecordedStartParams(pidFile)

	fmt.Println("backend:")
	if _, err := os.Stat(shared.DevelopmentBinary()); errors.Is(err, os.ErrNotExist) {
		fmt.Println("  never started from this checkout")
	} else if _, err := shared.RunBackend(root, params.Settings(params.Port), "daemon", "status"); err != nil {
		shared.Failf("backend status: %v", err)
	}

	frontend, err := shared.ReadPidFile(pidFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fmt.Println("frontend: not running")
	case err != nil:
		shared.Failf("%v", err)
	case shared.AliveMatches(frontend.PID, frontend.Path):
		fmt.Printf("frontend: running as PID %d (%s)\n", frontend.PID, shared.ProcessPath(frontend.PID))
	case shared.Alive(frontend.PID):
		fmt.Printf("frontend: PID %d is stale\n", frontend.PID)
	default:
		fmt.Printf("frontend: PID %d is not running\n", frontend.PID)
	}

	reportPort := func(label, port string) {
		number, err := strconv.Atoi(port)
		if err != nil || number <= 0 {
			return
		}
		if free, holder := shared.PortStatus(number); free {
			fmt.Printf("%s (:%d): free\n", label, number)
		} else {
			fmt.Printf("%s (:%d): held by %s\n", label, number, holder)
		}
	}
	reportPort("frontend port", params.Port)
	reportPort("backend port", shared.DevBackendPort)
	reportPort("admin port (loopback)", params.AdminPort)
	fmt.Println("Events: query with make log")
	fmt.Printf("Frontend log: %s\n", shared.DefaultFrontendLog())
}
