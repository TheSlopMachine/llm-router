//go:build !linux

package main

import (
	"fmt"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
)

// printHostStats needs Linux procfs: the gateway runs only in Linux
// containers.
func printHostStats() error {
	return fmt.Errorf("%s runs on Linux only", dockergateway.CommandHostStats)
}
