package luaplugin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestParseManifestAllowsUnknownFieldsForFutureAPI(t *testing.T) {
	future := []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/future",
  name = "Future",
  version = "2.0.0",
  api = "4.0",
  hosts = { "example.com" },
  future_capability = { streaming_v2 = true },
}
`)
	manifest, err := ParseManifest(future)
	if err != nil {
		t.Fatalf("ParseManifest future API: %v", err)
	}
	if manifest.ID != "tester/future" || manifest.Name != "Future" || manifest.Version != "2.0.0" || manifest.API != "4.0.0" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	compat := Compatibility(manifest.API)
	if compat.Compatible || compat.Reason != "too_new" {
		t.Fatalf("expected too_new compatibility, got %+v", compat)
	}

	currentUnknown := []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/bad",
  name = "Bad",
  version = "1.0.0",
  api = "3.0",
  hosts = { "example.com" },
  unknown_field = true,
}
`)
	if _, err := ParseManifest(currentUnknown); err == nil || !strings.Contains(err.Error(), "unknown_field") {
		t.Fatalf("expected strict unknown field failure for current API, got %v", err)
	}
}

func TestInstallReplacesIncompatiblePluginRegardlessOfVersion(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	legacyRow := record.Plugin{
		ID:               "tester/legacy",
		DisplayName:      "Legacy",
		Author:           "tester",
		Version:          "9.0.0",
		PluginAPIVersion: "2.0.0",
		Description:      "Old plugin",
		License:          "MIT",
		OriginPath:       "llm-router-plugins/legacy.lua",
		Declarations:     map[string]any{"handlers": map[string][]string{"legacy": {"chat"}}},
		Source:           []byte("-- legacy 2.0 plugin"),
		InstalledAt:      now,
		UpdatedAt:        now,
	}
	if err := query.Create(ctx, database.Handle, &legacyRow); err != nil {
		t.Fatalf("seed legacy plugin: %v", err)
	}
	if err := service.rebuild(ctx); err != nil {
		t.Fatalf("rebuild: %v", err)
	}

	replacement := []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/legacy",
  name = "Legacy",
  version = "3.0.0",
  api = "3.0",
  hosts = { "example.com" },
}
plugin.provider("legacy", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	installed, err := service.Install(ctx, InstallRequest{Source: replacement})
	if err != nil {
		t.Fatalf("replacing incompatible plugin must not fail as downgrade: %v", err)
	}
	if installed.Version != "3.0.0" || installed.PluginAPI != "3.0.0" {
		t.Fatalf("unexpected installed record: %+v", installed)
	}

	// Downgrading an already compatible plugin still requires Force.
	older := []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/legacy",
  name = "Legacy",
  version = "2.9.0",
  api = "3.0",
  hosts = { "example.com" },
}
plugin.provider("legacy", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	if _, err := service.Install(ctx, InstallRequest{Source: older}); !errors.Is(err, ErrDowngrade) {
		t.Fatalf("expected ErrDowngrade for compatible plugin downgrade, got %v", err)
	}
	if _, err := service.Install(ctx, InstallRequest{Source: older, Force: true}); err != nil {
		t.Fatalf("forced downgrade failed: %v", err)
	}
}

type memoryProviderDirectory struct {
	instance *models.ProviderInstance
}

func (directory *memoryProviderDirectory) Get(_ context.Context, _ string) (*models.ProviderInstance, error) {
	copied := *directory.instance
	return &copied, nil
}

func (directory *memoryProviderDirectory) ListByType(_ context.Context, typeKey string) ([]*models.ProviderInstance, error) {
	if directory.instance.TypeKey != typeKey {
		return nil, nil
	}
	copied := *directory.instance
	return []*models.ProviderInstance{&copied}, nil
}

func (directory *memoryProviderDirectory) SaveSettings(context.Context, string, map[string]any) error {
	return nil
}

func (directory *memoryProviderDirectory) SetMigrating(context.Context, string, bool, string) error {
	return nil
}

func (directory *memoryProviderDirectory) SetMigratedVersion(_ context.Context, _ string, version string) error {
	directory.instance.MigratedVersion = version
	return nil
}

func TestInstallAllowsSameVersionReuploadWithoutForce(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	directory := &memoryProviderDirectory{
		instance: &models.ProviderInstance{ID: "prov-reupload", TypeKey: "reupload"},
	}
	service.SetProviderDirectory(directory)
	ctx := context.Background()

	buildSource := func(version, marker string) []byte {
		return []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/reupload",
  name = "Reupload",
  version = "` + version + `",
  api = "3.0",
  hosts = { "example.com" },
}
plugin.migrations {
  {
    version = "1.0.0",
    storage = function(ctx)
      local store = ctx.storage("state")
      local count = store:get("count") or 0
      store:set("count", count + 1)
    end,
  },
}
plugin.provider("reupload", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
-- ` + marker + "\n")
	}

	// Install 0.9.0 without migrations first, then update to 1.0.0 so the 1.0.0 step runs once.
	initial := []byte(`local plugin = require("plugin")
plugin.manifest {
  id = "tester/reupload",
  name = "Reupload",
  version = "0.9.0",
  api = "3.0",
  hosts = { "example.com" },
}
plugin.provider("reupload", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`)
	first, err := service.Install(ctx, InstallRequest{Source: initial})
	if err != nil {
		t.Fatalf("install 0.9.0: %v", err)
	}
	updated, err := service.Install(ctx, InstallRequest{Source: buildSource("1.0.0", "first")})
	if err != nil {
		t.Fatalf("update to 1.0.0: %v", err)
	}
	count, err := service.GetStorageSQLite(ctx, "tester/reupload", "state", "count")
	if err != nil || count != float64(1) {
		t.Fatalf("expected migration count 1 after 0.9.0 -> 1.0.0, got %#v (err=%v)", count, err)
	}

	secondSource := buildSource("1.0.0", "second")
	reuploaded, err := service.Install(ctx, InstallRequest{Source: secondSource})
	if err != nil {
		t.Fatalf("same-version reupload without Force failed: %v", err)
	}
	if !reuploaded.InstalledAt.Equal(first.InstalledAt) {
		t.Fatalf("InstalledAt changed on reupload: got %v, want %v", reuploaded.InstalledAt, first.InstalledAt)
	}
	if string(reuploaded.Source) != string(secondSource) {
		t.Fatalf("stored source was not replaced on same-version reupload")
	}
	if reuploaded.Version != updated.Version {
		t.Fatalf("version mismatch: got %q, want %q", reuploaded.Version, updated.Version)
	}
	count, err = service.GetStorageSQLite(ctx, "tester/reupload", "state", "count")
	if err != nil || count != float64(1) {
		t.Fatalf("expected migration count to stay 1 on same-version reupload, got %#v (err=%v)", count, err)
	}
}

func TestLegacyProxyPluginReturnsEmptySlices(t *testing.T) {
	legacy := &PluginRecord{ID: "tester/legacy-proxy", PluginAPI: "1.4"}
	if got := legacy.ProxySourceKeys(); got == nil || len(got) != 0 {
		t.Fatalf("ProxySourceKeys() = %#v, want non-nil empty slice", got)
	}
	if got := legacy.Subsystems(); got == nil || len(got) != 0 {
		t.Fatalf("Subsystems() = %#v, want non-nil empty slice", got)
	}
}
