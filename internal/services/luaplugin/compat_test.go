package luaplugin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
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
