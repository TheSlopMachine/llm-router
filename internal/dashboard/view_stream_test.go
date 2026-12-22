package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

const liveViewSource = `local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")

plugin.manifest { id = "tester/live-view", name = "Live View", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

local live = ui.view("live", {
  init = function() return { ticks = 0, others = 0, picked = "none", timed = false } end,
  render = function(view)
    local state = view.state
    return ui.vstack {
      ui.text("ticks=" .. state.ticks .. " others=" .. state.others .. " picked=" .. state.picked .. " timed=" .. tostring(state.timed)),
      ui.interval { key = "a", every = "1s", on_tick = "tick", immediate = true },
      ui.interval { key = "b", every = "1s", on_tick = "other", immediate = true },
      ui.timeout { key = "c", after = "100ms", on_fire = "timed" },
      ui.button { "Toast", on_click = "toast" },
      ui.table { key = "rows", columns = { { key = "name", title = "Name" } }, rows = "rows" },
    }
  end,
  actions = {
    tick = function(view) view.state.ticks = view.state.ticks + 1 end,
    other = function(view) view.state.others = view.state.others + 1 end,
    timed = function(view) view.state.timed = true end,
    toast = function(view) view:toast("done", "success") end,
    pick = function(view, ctx, args) view.state.picked = args.id end,
  },
  data = {
    rows = function(view, ctx, query)
      if query.search == "fail" then error(errors.invalid_request("bad search")) end
      return { total = 1, rows = { { name = ui.button { "Pick", on_click = { "pick", id = "r1" } } } } }
    end,
  },
})

plugin.provider("liveview", {
  pages = { { id = "live", title = "Live", view = live } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

func openLiveView(t *testing.T) (*luaplugin.Service, *luaplugin.ViewRender) {
	t.Helper()
	h, providerService, database := newProvidersUIHandler(t)
	ctx := context.Background()
	service, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	if _, err := service.InstallSQLite(ctx, []byte(liveViewSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	providerService.SetLuaService(service)
	h.luaService = service
	if err := providerService.EnsureSeeded(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	instances, err := providerService.GetByType(ctx, "liveview")
	if err != nil || len(instances) != 1 {
		t.Fatalf("provider missing: %v %v", instances, err)
	}
	render, err := service.OpenView(ctx, luaplugin.ViewOpen{Login: "login", Slot: luaplugin.SlotPage, Page: "live", View: "live", ProviderID: instances[0].ID})
	if err != nil || render.Crashed {
		t.Fatalf("open: %+v %v", render, err)
	}
	return service, render
}

// waitRender reads stream renders until one contains every text.
func waitRender(t *testing.T, messages <-chan luaplugin.ViewMessage, texts ...string) *luaplugin.ViewRender {
	t.Helper()
	deadline := time.After(10 * time.Second)
	last := ""
	for {
		select {
		case message, open := <-messages:
			if !open {
				t.Fatalf("stream closed, last render %s", last)
			}
			render, ok := message.Data.(*luaplugin.ViewRender)
			if !ok {
				continue
			}
			encoded, _ := json.Marshal(render)
			last = string(encoded)
			missing := false
			for _, text := range texts {
				missing = missing || !strings.Contains(last, text)
			}
			if !missing {
				return render
			}
		case <-deadline:
			t.Fatalf("no render with %v, last %s", texts, last)
		}
	}
}

func TestViewTimersRunOnTheServer(t *testing.T) {
	service, opened := openLiveView(t)
	time.Sleep(200 * time.Millisecond)
	messages, leave, err := service.ViewStream("login", opened.Session)
	if err != nil {
		t.Fatal(err)
	}
	first := waitRender(t, messages)
	if first.Revision != opened.Revision {
		t.Fatalf("timers must wait for a browser: revision %d, opened at %d", first.Revision, opened.Revision)
	}
	// Both intervals come due together; neither pushes the other out.
	waitRender(t, messages, "ticks=2 others=2", "timed=true")
	leave()

	missed, err := service.ViewEvent(context.Background(), "login", opened.Session, 0, "", nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	messages, leave, err = service.ViewStream("login", opened.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	if back := waitRender(t, messages); back.Revision < missed.Revision {
		t.Fatalf("a returning browser got revision %d, want at least %d", back.Revision, missed.Revision)
	}
	waitRender(t, messages, "ticks=3 others=3")
}

func TestLoadedRowActionsOutliveRenders(t *testing.T) {
	service, opened := openLiveView(t)
	ctx := context.Background()
	rows, err := service.ViewData(ctx, "login", opened.Session, luaplugin.ViewQuery{Key: "rows"})
	if err != nil {
		t.Fatal(err)
	}
	pick := findHandle([]any{rows.Rows[0].(map[string]any)["name"]})
	if pick == "" {
		t.Fatalf("no row action: %+v", rows.Rows)
	}
	for step := 1; step <= 3; step++ {
		render, err := service.ViewEvent(ctx, "login", opened.Session, 0, "", nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if render.Revision != opened.Revision+step {
			t.Fatalf("revision %d after %d renders: loading rows must not render", render.Revision, step)
		}
	}
	render, err := service.ViewEvent(ctx, "login", opened.Session, 0, pick, nil, nil, "")
	if err != nil {
		t.Fatalf("row action went stale: %v", err)
	}
	if encoded, _ := json.Marshal(render.Tree); !strings.Contains(string(encoded), "picked=r1") {
		t.Fatalf("row action did not run: %s", encoded)
	}
	if _, err := service.ViewData(ctx, "login", opened.Session, luaplugin.ViewQuery{Key: "rows", Search: "fail"}); err == nil || !strings.Contains(err.Error(), "bad search") {
		t.Fatalf("loader error: %v", err)
	}
}
