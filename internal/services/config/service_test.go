package config

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// checks returns a pointer for RouterConfiguration.ProxyMaxChecks.
func checks(value int) *int { return &value }

// flag returns a pointer for the proxy switch fields.
func flag(value bool) *bool { return &value }

// text returns a pointer for the calendar fields.
func text(value string) *string { return &value }

func TestConfigCalendar(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)
	check := func(step string, location string, weekStart time.Weekday) {
		t.Helper()
		got, err := service.Calendar(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got.Location.String() != location || got.WeekStart != weekStart {
			t.Errorf("%s: got %s from %s, want %s from %s", step, got.Location, got.WeekStart, location, weekStart)
		}
	}
	put := func(configuration models.RouterConfiguration) {
		t.Helper()
		if err := service.PutSettings(ctx, configuration); err != nil {
			t.Fatalf("put %+v: %v", configuration, err)
		}
	}
	check("no row", time.Local.String(), time.Monday)
	put(models.RouterConfiguration{})
	check("row without calendar", time.Local.String(), time.Monday)
	put(models.RouterConfiguration{TimeZone: text("Europe/Berlin"), WeekStart: text("sunday")})
	check("stored", "Europe/Berlin", time.Sunday)
	put(models.RouterConfiguration{DisableTelemetry: true})
	check("unrelated write", "Europe/Berlin", time.Sunday)
	put(models.RouterConfiguration{TimeZone: text("")})
	check("back to the host", time.Local.String(), time.Sunday)

	for _, configuration := range []models.RouterConfiguration{
		{TimeZone: text("Mars/Olympus")}, {TimeZone: text("Local")}, {WeekStart: text("Monday")}, {WeekStart: text("")},
	} {
		if err := service.PutSettings(ctx, configuration); err == nil {
			t.Errorf("put %+v succeeded, want validation error", configuration)
		}
	}
}

func TestConfigLogLevel(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)
	var notified []string
	service.SetOnLogLevel(func(level string) {
		notified = append(notified, level)
	})
	check := func(step, want string) {
		t.Helper()
		got, err := service.LogLevel(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", step, got, want)
		}
	}
	put := func(configuration models.RouterConfiguration) {
		t.Helper()
		if err := service.PutSettings(ctx, configuration); err != nil {
			t.Fatalf("put %+v: %v", configuration, err)
		}
	}
	check("no row", "")
	put(models.RouterConfiguration{})
	check("row without log level", "")
	put(models.RouterConfiguration{LogLevel: text("debug")})
	check("debug stored", "debug")
	put(models.RouterConfiguration{DisableTelemetry: true})
	check("unrelated write preserves log level", "debug")
	put(models.RouterConfiguration{LogLevel: text("warning")})
	check("warning normalized to warn", "warn")
	put(models.RouterConfiguration{LogLevel: text("")})
	check("cleared to default", "")

	if err := service.PutSettings(ctx, models.RouterConfiguration{LogLevel: text("trace")}); err == nil {
		t.Errorf("put trace succeeded, want validation error")
	}
	wantNotified := []string{"debug", "warn", ""}
	if !reflect.DeepEqual(notified, wantNotified) {
		t.Errorf("notified = %v, want %v", notified, wantNotified)
	}
}

func TestConfigDirectIPv6(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)
	for _, step := range []struct {
		name  string
		write *bool
		want  bool
	}{{"no row", nil, false}, {"on", flag(true), true}, {"unrelated write", nil, true}, {"off", flag(false), false}} {
		if step.name != "no row" {
			if err := service.PutSettings(ctx, models.RouterConfiguration{DirectIPv6: step.write}); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
		}
		if got, err := service.DirectIPv6(ctx); err != nil || got != step.want {
			t.Errorf("%s: got %v, %v, want %v", step.name, got, err, step.want)
		}
	}
}

func setupSQLiteService(t *testing.T) *Service {
	t.Helper()
	return New(testutil.SetupTestSQLite(t))
}

func TestConfigSettingsMissReturnsZero(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	configuration, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings on empty table: %v", err)
	}
	if configuration != (models.RouterConfiguration{}) {
		t.Errorf("miss holds %+v, want zero configuration", configuration)
	}
}

func TestConfigPutSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	uploadLimit := int64(64 << 20)
	want := models.RouterConfiguration{DisableTelemetry: true, ModelsFilter: "enabled", ProxyMaxChecks: checks(0), ProxyEnabled: flag(true), ProxyPoolEnabled: flag(true), DirectIPv6: flag(true), MaxUploadBytes: &uploadLimit, FetchRemoteURLs: flag(true), PluginsAutoUpdate: flag(true), TimeZone: text("Asia/Kathmandu"), WeekStart: text("sunday"), LogLevel: text("debug")}
	if err := service.PutSettings(ctx, want); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	got, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip holds %+v, want %+v", got, want)
	}
}

func TestConfigPutSettingsEmptyFilterStoresAll(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	if err := service.PutSettings(ctx, models.RouterConfiguration{}); err != nil {
		t.Fatalf("put settings with empty filter: %v", err)
	}
	got, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ModelsFilter != "all" {
		t.Errorf("models filter is %q, want all", got.ModelsFilter)
	}
}

func TestConfigPutSettingsInvalidFilterRejected(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	if err := service.PutSettings(ctx, models.RouterConfiguration{ModelsFilter: "bogus"}); err == nil {
		t.Fatalf("put settings with bogus filter succeeded, want validation error")
	}
	got, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got != (models.RouterConfiguration{}) {
		t.Errorf("rejected write holds %+v, want zero configuration", got)
	}
}

func TestConfigSQLiteMethodsFailClosedWithoutHandle(t *testing.T) {
	ctx := context.Background()
	service := New(nil)

	if _, err := service.GetSettings(ctx); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("get settings without sqlite returns %v, want invalid input", err)
	}
	if err := service.PutSettings(ctx, models.RouterConfiguration{}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Errorf("put settings without sqlite returns %v, want invalid input", err)
	}
}

func TestConfigProxyMaxChecksStoredAndPreserved(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	if err := service.PutSettings(ctx, models.RouterConfiguration{ProxyMaxChecks: checks(120)}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	got, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyMaxChecks == nil || *got.ProxyMaxChecks != 120 {
		t.Fatalf("proxy max checks = %v, want 120", got.ProxyMaxChecks)
	}

	// A writer that does not know the field must not reset it.
	if err := service.PutSettings(ctx, models.RouterConfiguration{DisableTelemetry: true}); err != nil {
		t.Fatalf("put settings without the field: %v", err)
	}
	got, err = service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyMaxChecks == nil || *got.ProxyMaxChecks != 120 {
		t.Fatalf("proxy max checks after unrelated write = %v, want 120", got.ProxyMaxChecks)
	}

	// Zero is an explicit value: adaptive mode.
	if err := service.PutSettings(ctx, models.RouterConfiguration{ProxyMaxChecks: checks(0), ProxyEnabled: flag(true), ProxyPoolEnabled: flag(true)}); err != nil {
		t.Fatalf("put settings with zero: %v", err)
	}
	got, err = service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyMaxChecks == nil || *got.ProxyMaxChecks != 0 {
		t.Fatalf("proxy max checks after zero = %v, want 0", got.ProxyMaxChecks)
	}
}

func TestConfigProxyMaxChecksRangeRejected(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	for _, value := range []int{-1, models.MaxProxyChecks + 1} {
		if err := service.PutSettings(ctx, models.RouterConfiguration{ProxyMaxChecks: checks(value)}); err == nil {
			t.Fatalf("put settings with proxy_max_checks=%d succeeded, want validation error", value)
		}
	}
}

func TestConfigProxySwitchesStoredAndPreserved(t *testing.T) {
	ctx := context.Background()
	service := setupSQLiteService(t)

	if err := service.PutSettings(ctx, models.RouterConfiguration{ProxyEnabled: flag(false), ProxyPoolEnabled: flag(true)}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	got, err := service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyEnabled == nil || *got.ProxyEnabled || got.ProxyPoolEnabled == nil || !*got.ProxyPoolEnabled {
		t.Fatalf("switches = %v / %v, want off / on", got.ProxyEnabled, got.ProxyPoolEnabled)
	}

	// A writer that does not know the switches must not turn the proxies back on.
	if err := service.PutSettings(ctx, models.RouterConfiguration{DisableTelemetry: true}); err != nil {
		t.Fatalf("put settings without switches: %v", err)
	}
	got, err = service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyEnabled == nil || *got.ProxyEnabled {
		t.Fatalf("proxy switch after unrelated write = %v, want it kept off", got.ProxyEnabled)
	}

	if err := service.PutSettings(ctx, models.RouterConfiguration{ProxyPoolEnabled: flag(false)}); err != nil {
		t.Fatalf("put pool switch: %v", err)
	}
	got, err = service.GetSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.ProxyEnabled == nil || *got.ProxyEnabled || got.ProxyPoolEnabled == nil || *got.ProxyPoolEnabled {
		t.Fatalf("switches = %v / %v, want off / off", got.ProxyEnabled, got.ProxyPoolEnabled)
	}
}
