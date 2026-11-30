package main

import (
	"encoding/json"
	"fmt"
	"os"
	"syscall"

	"github.com/TheSlopMachine/llm-router/internal/dockergateway"
)

// printHostStats prints the Docker host counters as one JSON line.
func printHostStats() error {
	var stats dockergateway.HostStats
	for path, read := range map[string]func(*os.File) error{
		"/proc/stat":    func(file *os.File) error { return stats.ReadProcStat(file) },
		"/proc/meminfo": func(file *os.File) error { return stats.ReadMeminfo(file) },
	} {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		err = read(file)
		file.Close()
		if err != nil {
			return err
		}
	}
	var filesystem syscall.Statfs_t
	if err := syscall.Statfs("/", &filesystem); err != nil {
		return fmt.Errorf("statfs /: %w", err)
	}
	stats.StorageTotal = filesystem.Blocks * uint64(filesystem.Bsize)
	stats.StorageFree = filesystem.Bfree * uint64(filesystem.Bsize)
	return json.NewEncoder(os.Stdout).Encode(stats)
}
