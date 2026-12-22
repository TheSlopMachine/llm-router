package plugintest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func suiteEnvironment(t *testing.T, plugin string) *environment {
	t.Helper()
	testutil.InstallTestCredentialKey(t)
	source, err := os.ReadFile(filepath.Join("testdata", plugin))
	if err != nil {
		t.Fatal(err)
	}
	template, err := newDatabaseTemplate(context.Background(), filepath.Join(t.TempDir(), "template"))
	if err != nil {
		t.Fatal(err)
	}
	env, err := newEnvironment(context.Background(), filepath.Join(t.TempDir(), "case"), template, Options{Source: source}, newFrozenClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(env.close)
	return env
}

func watchOpen(instance *models.ProviderInstance) luaplugin.ViewOpen {
	return luaplugin.ViewOpen{Login: "operator", ProviderID: instance.ID, Slot: luaplugin.SlotPage, Page: "watch", View: "watcher"}
}

// An open view hears changes the plugin did not make itself: a credential
// the dashboard saves and a meter reading.
func TestViewsHearRouterTopics(t *testing.T) {
	env := suiteEnvironment(t, "runtime.lua")
	instance, err := env.instance("runtime")
	if err != nil {
		t.Fatal(err)
	}
	render, err := env.runtime.OpenView(env.ctx, watchOpen(instance))
	if err != nil {
		t.Fatal(err)
	}
	messages, leave, err := env.runtime.ViewStream("operator", render.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	waitFor := func(text string) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		last := ""
		for {
			select {
			case message := <-messages:
				encoded, err := json.Marshal(message.Data)
				if err != nil {
					t.Fatal(err)
				}
				last = string(encoded)
				if strings.Contains(last, text) {
					return
				}
			case <-deadline:
				t.Fatalf("the view never shows %q, last render %s", text, last)
			}
		}
	}

	created, err := env.credentials.CreateRaw(env.ctx, instance.ID, "Key", map[string]any{"access_token": "one"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	waitFor("credentials 1 ")
	label := "Renamed"
	if err := env.credentials.UpdateDetails(env.ctx, created.ID, &label, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitFor("credentials 2 ")
	limit, left := 100.0, 40.0
	if err := env.meters.Observe(env.ctx, luaplugin.MeterScope{ProviderID: instance.ID, Meter: "requests", CredentialID: created.ID}, luaplugin.MeterObservation{Limit: &limit, Remaining: &left}); err != nil {
		t.Fatal(err)
	}
	waitFor("meters 1 ")
	meta := luaplugin.HandlerMeta{ProviderID: instance.ID, TypeKey: instance.TypeKey, Model: models.ModelId(instance.ID + "/command"), ProviderConfig: instance.Config}
	if _, err := env.runtime.Complete(env.ctx, meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "publish"}}}); err != nil {
		t.Fatal(err)
	}
	waitFor("custom from chat")
}

// One login cannot open views without bound. A closed one makes room, and
// another login is not affected.
func TestViewSessionsAreLimitedPerLogin(t *testing.T) {
	env := suiteEnvironment(t, "runtime.lua")
	instance, err := env.instance("runtime")
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for range pluginspec.ViewSessionsPerLogin {
		render, err := env.runtime.OpenView(env.ctx, watchOpen(instance))
		if err != nil {
			t.Fatal(err)
		}
		last = render.Session
	}
	if _, err := env.runtime.OpenView(env.ctx, watchOpen(instance)); !errors.Is(err, luaplugin.ErrViewSessionLimit) {
		t.Fatalf("one more view: %v", err)
	}
	other := watchOpen(instance)
	other.Login = "someone"
	if _, err := env.runtime.OpenView(env.ctx, other); err != nil {
		t.Fatalf("another login: %v", err)
	}
	if err := env.runtime.CloseView(env.ctx, "operator", last); err != nil {
		t.Fatal(err)
	}
	if _, err := env.runtime.OpenView(env.ctx, watchOpen(instance)); err != nil {
		t.Fatalf("after a close: %v", err)
	}
}
