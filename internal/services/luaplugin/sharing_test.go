package luaplugin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"gorm.io/gorm/clause"
)

// These tests cover what calls that run at once share: credential slots,
// token refreshes, the cache and the locks.

const sharingPlugin = `
local plugin = require("plugin")
local ui = require("ui")
local time = require("time")

plugin.manifest { id = "test/sharing", name = "Sharing", version = "1.0.0", api = "3.0", hosts = { "api.sharing.example" } }

plugin.provider("sharing", {
  credentials = {
    ui.raw_json_form,
    concurrency = function(credential) return credential.data.slots end,
    queue = "QUEUE",
    refresh = function(ctx, credential)
      local response = ctx.http:post("https://api.sharing.example/token", { bearer = credential.data.refresh_token })
      return { access_token = "new", refresh_token = "second" }, time.now() + 3600
    end,
    on_delete = function(ctx, credential)
      local response = ctx.http:post("https://api.sharing.example/forget", { bearer = credential.data.access_token })
      if not response.ok then error("the account stays") end
    end,
  },
  models = { { name = "chat" }, { name = "cache" }, { name = "lock" } },
  chat = function(ctx, request, reply)
    if request.model == "cache" then
      reply:text(ctx.cache:remember("key", "1m", function()
        return ctx.http:get("https://api.sharing.example/value").body
      end))
    elseif request.model == "lock" then
      ctx:lock("name", "10s", function() ctx.http:get("https://api.sharing.example/locked") end)
      reply:text("done")
    else
      local response = ctx:attempt {
        send = function(try) return try.http:post("https://api.sharing.example/chat", { bearer = try.credential.data.access_token }) end,
      }
      reply:text(response.body)
    end
    reply:finish("stop")
  end,
})
`

func sharingService(t *testing.T, queue string, reply func(request *http.Request) *http.Response, credentials ...*models.Credential) *Service {
	t.Helper()
	service := newService(nil)
	service.SetCredentialStore(newMemoryCredentials(credentials...))
	service.SetUsageRecorder(newMemoryUsage())
	service.SetMockTransport(&mockUpstream{reply: reply})
	installTestRecord(t, service, strings.ReplaceAll(sharingPlugin, "QUEUE", queue))
	return service
}

func sharingCredential(id string, data map[string]any) *models.Credential {
	merged := map[string]any{"slots": 1, "access_token": "token-" + id, "refresh_token": "first"}
	for key, value := range data {
		merged[key] = value
	}
	return &models.Credential{ID: id, ProviderID: "sharing", Data: merged, CreatedAt: time.Now()}
}

func askSharing(service *Service, model string) (string, error) {
	meta := HandlerMeta{TypeKey: "sharing", ProviderID: "sharing", Model: models.ModelId("sharing/" + model), ProviderConfig: map[string]any{}}
	response, err := service.Complete(context.Background(), meta, &models.ChatCompletionRequest{Model: meta.Model, Messages: []models.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		return "", err
	}
	return response.Choices[0].Message.Content, nil
}

// askTogether sends count requests at once.
func askTogether(service *Service, model string, count int) []error {
	failures := make([]error, count)
	var group sync.WaitGroup
	for index := range count {
		group.Add(1)
		go func() {
			defer group.Done()
			_, failures[index] = askSharing(service, model)
		}()
	}
	group.Wait()
	return failures
}

func requireNoErrors(t *testing.T, failures []error) {
	t.Helper()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
}

// A busy credential is skipped, and a call that finds every one busy fails
// at once without a queue.
func TestBusyCredentialsAreSkipped(t *testing.T) {
	arrived := make(chan string, 3)
	proceed := make(chan struct{})
	service := sharingService(t, "0s", func(request *http.Request) *http.Response {
		arrived <- request.Header.Get("Authorization")
		<-proceed
		return answer(200, "text/plain", "ok", nil)
	}, sharingCredential("a", nil), sharingCredential("b", nil))

	finished := make(chan []error, 1)
	go func() { finished <- askTogether(service, "chat", 2) }()
	if first, second := <-arrived, <-arrived; first == second {
		t.Fatalf("both calls used %s", first)
	}
	_, err := askSharing(service, "chat")
	var pluginError *PluginError
	if !errors.As(err, &pluginError) || pluginError.Err.Code != luaerror.CodeRateLimit || pluginError.Err.Message != "every credential is busy" {
		t.Fatalf("third call: %v", err)
	}
	close(proceed)
	requireNoErrors(t, <-finished)
	if text, err := askSharing(service, "chat"); err != nil || text != "ok" {
		t.Fatalf("after the calls: %q, %v", text, err)
	}
}

// With a queue every call gets its turn, and none overlaps another.
func TestQueuedCallsTakeTurns(t *testing.T) {
	var running, peak, served atomic.Int32
	service := sharingService(t, "30s", func(*http.Request) *http.Response {
		current := running.Add(1)
		defer running.Add(-1)
		for {
			seen := peak.Load()
			if current <= seen || peak.CompareAndSwap(seen, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		served.Add(1)
		return answer(200, "text/plain", "ok", nil)
	}, sharingCredential("a", map[string]any{"slots": 2}))

	requireNoErrors(t, askTogether(service, "chat", 16))
	if served.Load() != 16 || peak.Load() != 2 {
		t.Fatalf("served %d calls, %d at once; want 16 and 2", served.Load(), peak.Load())
	}
}

// Calls that meet an expired token share one refresh, and so does a call
// that read the credential before the refresh: the upstream takes a refresh
// token only once.
func TestExpiredTokenRefreshesOnce(t *testing.T) {
	var refreshes atomic.Int32
	expired := time.Now().Add(-time.Minute)
	credential := sharingCredential("a", map[string]any{"slots": 100})
	credential.ExpiresAt = &expired
	service := sharingService(t, "0s", func(request *http.Request) *http.Response {
		if request.URL.Path == "/token" {
			if request.Header.Get("Authorization") != "Bearer first" {
				t.Errorf("refresh sent %q", request.Header.Get("Authorization"))
			}
			refreshes.Add(1)
			time.Sleep(20 * time.Millisecond)
			return answer(200, "application/json", "{}", nil)
		}
		if request.Header.Get("Authorization") != "Bearer new" {
			t.Errorf("a call sent %q", request.Header.Get("Authorization"))
		}
		return answer(200, "text/plain", "ok", nil)
	}, credential)
	stale := *credential

	requireNoErrors(t, askTogether(service, "chat", 8))
	if refreshes.Load() != 1 {
		t.Fatalf("%d refreshes, want 1", refreshes.Load())
	}

	pluginRecord, err := service.Lookup("sharing")
	if err != nil {
		t.Fatal(err)
	}
	instance := &models.ProviderInstance{ID: "sharing", TypeKey: "sharing"}
	if err := service.run(callSpec{ctx: context.Background(), record: pluginRecord, providerKey: "sharing", instance: instance, kind: kindJob, timeout: time.Minute}, func(inv *invocation) error {
		renewed, err := inv.refreshCredential(&stale)
		if err == nil && renewed.Data["access_token"] != "new" {
			t.Errorf("the late call got %v", renewed.Data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("%d refreshes after a late call, want 1", refreshes.Load())
	}
}

// Callers wait for one computation, and a lock spans calls and states.
func TestCacheAndLocksSpanCalls(t *testing.T) {
	var computed, inside, overlaps atomic.Int32
	service := sharingService(t, "0s", func(request *http.Request) *http.Response {
		if request.URL.Path == "/value" {
			computed.Add(1)
			time.Sleep(20 * time.Millisecond)
			return answer(200, "text/plain", "value", nil)
		}
		if inside.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(time.Millisecond)
		inside.Add(-1)
		return answer(200, "text/plain", "ok", nil)
	}, sharingCredential("a", nil))

	requireNoErrors(t, askTogether(service, "cache", 8))
	if computed.Load() != 1 {
		t.Errorf("the value was computed %d times, want 1", computed.Load())
	}
	requireNoErrors(t, askTogether(service, "lock", 8))
	if overlaps.Load() != 0 {
		t.Errorf("%d calls ran inside a held lock", overlaps.Load())
	}
}

// A failed on_delete stays in the database and runs again later with the
// last data of the credential, until it succeeds.
func TestDeleteHookRetriesFromTheOutbox(t *testing.T) {
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	status := http.StatusInternalServerError
	var tokens []string
	service := sharingService(t, "0s", func(request *http.Request) *http.Response {
		tokens = append(tokens, request.Header.Get("Authorization"))
		return answer(status, "text/plain", "", nil)
	})
	service.database, service.cache = database.Handle, database.Cache
	instance := &models.ProviderInstance{ID: "sharing", TypeKey: "sharing"}
	if err := service.CredentialDeleted(ctx, instance, sharingCredential("a", nil)); err != nil {
		t.Fatal(err)
	}

	pending := func(step string, attempts int) record.PluginHookOutbox {
		t.Helper()
		row, err := query.First[record.PluginHookOutbox](ctx, service.database, clause.Eq{Column: "credential_id", Value: "a"})
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if row.Attempts != attempts || len(tokens) != attempts {
			t.Fatalf("%s: %d attempts recorded, %d made, want %d", step, row.Attempts, len(tokens), attempts)
		}
		return row
	}
	service.drainOutbox(ctx)
	row := pending("first failure", 1)
	if !strings.Contains(row.LastError, "the account stays") || time.Until(row.NextAt) < 30*time.Second {
		t.Fatalf("queued row: %+v", row)
	}
	service.drainOutbox(ctx)
	pending("before the retry is due", 1)

	due := func() {
		t.Helper()
		if _, err := query.Update[record.PluginHookOutbox](ctx, service.database, "next_at", time.Now().UTC().Add(-time.Second), clause.Eq{Column: "id", Value: row.ID}); err != nil {
			t.Fatal(err)
		}
	}
	due()
	service.drainOutbox(ctx)
	if later := pending("second failure", 2); time.Until(later.NextAt) < 90*time.Second {
		t.Fatalf("the wait does not grow: next at %s", later.NextAt)
	}

	status = http.StatusOK
	due()
	service.drainOutbox(ctx)
	if count, err := service.PendingDeleteHooks(ctx, "sharing"); err != nil || count != 0 {
		t.Fatalf("%d retries left, %v", count, err)
	}
	if len(tokens) != 3 || tokens[2] != "Bearer token-a" {
		t.Fatalf("calls: %v", tokens)
	}
}
