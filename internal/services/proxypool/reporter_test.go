package proxypool

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	proxypoollib "github.com/TheSlopMachine/proxypool/v2"
)

func TestFormatBanReasons(t *testing.T) {
	got := formatBanReasons(map[proxypoollib.FailReason]int{
		proxypoollib.FailRefused: 3,
		proxypoollib.FailTimeout: 10,
		proxypoollib.FailDNS:     0,
		proxypoollib.FailTLS:     3,
		proxypoollib.FailNone:    99,
	})
	if got != "timeout=10 refused=3 tls=3" {
		t.Fatalf("formatBanReasons = %q", got)
	}
}

func TestSlogReporterLevels(t *testing.T) {
	var buffer bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelInfo}))
	reporter := newSlogReporter(logger)
	reporter.ReportProxy(proxypoollib.ProxyReport{URL: "http://127.0.0.1:8080"})
	if buffer.Len() != 0 {
		t.Fatal("ReportProxy must be silent below debug level")
	}

	reporter.ReportStats(proxypoollib.PoolStats{
		Mode: proxypoollib.ModeBackground,
		Net:  proxypoollib.NetSnapshot{State: proxypoollib.NetDegraded},
	})
	if buffer.Len() != 0 {
		t.Fatal("ReportStats must be silent below debug level")
	}

	buffer.Reset()
	debugLogger := slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reporter.SetLogger(debugLogger)
	reporter.ReportStats(proxypoollib.PoolStats{
		Mode: proxypoollib.ModeBackground,
		Net:  proxypoollib.NetSnapshot{State: proxypoollib.NetDegraded},
	})
	if !strings.Contains(buffer.String(), "Proxy pool stats") {
		t.Fatal("ReportStats must emit debug")
	}
	if !strings.Contains(buffer.String(), "level=DEBUG") {
		t.Fatalf("ReportStats must be debug, got %q", buffer.String())
	}

	buffer.Reset()
	infoLogger := slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelInfo}))
	reporter.SetLogger(infoLogger)
	reporter.ReportEvent(proxypoollib.PoolEvent{
		Kind:   "limit_change",
		Fields: map[string]string{"from": "90", "to": "95", "net": "good"},
	})
	if buffer.Len() != 0 {
		t.Fatal("limit_change must be silent below debug level")
	}

	buffer.Reset()
	reporter.ReportEvent(proxypoollib.PoolEvent{
		Kind:   "breaker_open",
		Fields: map[string]string{"net": "down"},
	})
	if !strings.Contains(buffer.String(), "level=WARN") {
		t.Fatalf("breaker_open must be warning, got %q", buffer.String())
	}
}

func TestPoolEventLevel(t *testing.T) {
	cases := []struct {
		name  string
		event proxypoollib.PoolEvent
		want  slog.Level
	}{
		{name: "panic", event: proxypoollib.PoolEvent{Kind: "panic"}, want: slog.LevelError},
		{name: "breaker open", event: proxypoollib.PoolEvent{Kind: "breaker_open"}, want: slog.LevelWarn},
		{name: "breaker close", event: proxypoollib.PoolEvent{Kind: "breaker_close"}, want: slog.LevelInfo},
		{name: "network down", event: proxypoollib.PoolEvent{Kind: "net_change", Fields: map[string]string{"to": string(proxypoollib.NetDown)}}, want: slog.LevelWarn},
		{name: "network degraded", event: proxypoollib.PoolEvent{Kind: "net_change", Fields: map[string]string{"to": string(proxypoollib.NetDegraded)}}, want: slog.LevelDebug},
		{name: "network good", event: proxypoollib.PoolEvent{Kind: "net_change", Fields: map[string]string{"to": string(proxypoollib.NetGood)}}, want: slog.LevelDebug},
		{name: "mode change", event: proxypoollib.PoolEvent{Kind: "mode_change"}, want: slog.LevelInfo},
		{name: "starved", event: proxypoollib.PoolEvent{Kind: "starved_change", Fields: map[string]string{"starved": "true"}}, want: slog.LevelDebug},
		{name: "starved cleared", event: proxypoollib.PoolEvent{Kind: "starved_change", Fields: map[string]string{"starved": "false"}}, want: slog.LevelDebug},
		{name: "limit change", event: proxypoollib.PoolEvent{Kind: "limit_change"}, want: slog.LevelDebug},
		{name: "ingest done", event: proxypoollib.PoolEvent{Kind: "ingest_done"}, want: slog.LevelDebug},
		{name: "demand created", event: proxypoollib.PoolEvent{Kind: "demand_created"}, want: slog.LevelDebug},
		{name: "demand satisfied", event: proxypoollib.PoolEvent{Kind: "demand_satisfied"}, want: slog.LevelDebug},
		{name: "demand expired", event: proxypoollib.PoolEvent{Kind: "demand_expired"}, want: slog.LevelDebug},
		{name: "require timeout", event: proxypoollib.PoolEvent{Kind: "require_timeout"}, want: slog.LevelDebug},
		{name: "unknown", event: proxypoollib.PoolEvent{Kind: "future_kind"}, want: slog.LevelInfo},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := poolEventLevel(testCase.event)
			if got != testCase.want {
				t.Fatalf("poolEventLevel(%q) = %s, want %s", testCase.event.Kind, got, testCase.want)
			}
		})
	}
}
