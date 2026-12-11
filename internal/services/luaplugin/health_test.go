package luaplugin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const healthPluginSource = `--- @plugin Health Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("health-type", {
  complete = function(ctx, request)
    return nil, { message = "boom", code = "server_error" }
  end,

  check_health = function(ctx, credential)
    if credential.id == "dead" then
      return { status = "unhealthy", message = "key revoked" }
    elseif credential.id == "flaky" then
      return { status = "unknown", message = "try later" }
    elseif credential.id == "broken" then
      return "not-a-table"
    end
    return { status = "healthy" }
  end,

  healthcheck_cooldown = 600,
})
`

func installHealthPlugin(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.InstallSQLite(context.Background(), []byte(healthPluginSource), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
}

func TestCheckHealth_Verdicts(t *testing.T) {
	service := setupService(t)
	installHealthPlugin(t, service)
	for id, want := range map[string]HealthStatus{
		"live":  HealthHealthy,
		"dead":  HealthUnhealthy,
		"flaky": HealthUnknown,
	} {
		status, _, err := service.CheckHealth(context.Background(), "health-type", &models.Credential{ID: id}, nil)
		if err != nil {
			t.Fatalf("id %s: %v", id, err)
		}
		if status != want {
			t.Fatalf("id %s: got %q, want %q", id, status, want)
		}
	}
	status, message, err := service.CheckHealth(context.Background(), "health-type", &models.Credential{ID: "dead"}, nil)
	if err != nil || status != HealthUnhealthy || message != "key revoked" {
		t.Fatalf("unhealthy must carry the message: %q %q %v", status, message, err)
	}
}

func TestCheckHealth_InvalidShapeIsInternal(t *testing.T) {
	service := setupService(t)
	installHealthPlugin(t, service)
	_, _, err := service.CheckHealth(context.Background(), "health-type", &models.Credential{ID: "broken"}, nil)
	var ierr *models.PluginInternalError
	if !errors.As(err, &ierr) {
		t.Fatalf("invalid verdict must be internal, got %T (%v)", err, err)
	}
}

func TestCheckHealth_MissingHandler(t *testing.T) {
	service := setupService(t)
	if _, err := service.InstallSQLite(context.Background(), []byte(`--- @plugin Bare Plugin
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("mark-type", {
  complete = function(ctx, request) return nil, { message = "no", code = "server_error" } end,
})`), PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, _, err := service.CheckHealth(context.Background(), "mark-type", &models.Credential{ID: "c1"}, nil)
	var nerr *notFoundError
	if !errors.As(err, &nerr) {
		t.Fatalf("missing handler must report not found, got %T (%v)", err, err)
	}
}

func TestHealthCooldown_OverrideAndDefault(t *testing.T) {
	service := setupService(t)
	installHealthPlugin(t, service)
	if got := service.HealthCooldown("health-type"); got != 10*time.Minute {
		t.Fatalf("override: got %v, want 10m", got)
	}
	if got := service.HealthCooldown("no-such-type"); got != DefaultHealthCooldown {
		t.Fatalf("default: got %v, want %v", got, DefaultHealthCooldown)
	}
}

func TestParseHealthCooldown_Bounds(t *testing.T) {
	service := setupService(t)
	bad := []string{"59", "86401", "1.5", `"soon"`}
	for _, v := range bad {
		src := `--- @plugin Bad Cooldown
--- @author tester
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com

llm_router.register("bad-type", {
  complete = function(ctx, request) end,
  healthcheck_cooldown = ` + v + `,
})
`
		if _, err := service.InstallSQLite(context.Background(), []byte(src), PluginOrigin{Manual: true}); err == nil {
			t.Fatalf("cooldown %s must reject install", v)
		}
	}
}
