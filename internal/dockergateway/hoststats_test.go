package dockergateway

import (
	"strings"
	"testing"
)

func TestReadProcStat(t *testing.T) {
	var stats HostStats
	text := "cpu  100 5 50 800 20 3 2 1 7 0\ncpu0 50 2 25 400 10 1 1 0 3 0\nintr 1\n"
	if err := stats.ReadProcStat(strings.NewReader(text)); err != nil {
		t.Fatalf("ReadProcStat: %v", err)
	}
	if stats.CPUTotal != 981 || stats.CPUBusy != 161 {
		t.Fatalf("total %d busy %d, want 981 and 161", stats.CPUTotal, stats.CPUBusy)
	}
}

func TestReadMeminfo(t *testing.T) {
	var stats HostStats
	text := "MemTotal:       16384 kB\nMemFree:         1024 kB\nMemAvailable:    8192 kB\n"
	if err := stats.ReadMeminfo(strings.NewReader(text)); err != nil {
		t.Fatalf("ReadMeminfo: %v", err)
	}
	if stats.MemoryTotal != 16384<<10 || stats.MemoryAvailable != 8192<<10 {
		t.Fatalf("memory %+v", stats)
	}
	if err := stats.ReadMeminfo(strings.NewReader("MemTotal: 1 kB\n")); err == nil {
		t.Fatal("meminfo without MemAvailable passed")
	}
}
