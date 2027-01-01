package meters

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

func key(model, group string) luaplugin.BlockScope {
	return luaplugin.BlockScope{ProviderID: "groq", CredentialID: "key-a", Model: model, Group: group}
}

func TestPauseDoublesUpToTheLongest(t *testing.T) {
	for refusals, want := range map[int]time.Duration{
		1: time.Minute, 2: 2 * time.Minute, 5: 16 * time.Minute, 9: 256 * time.Minute, 10: 6 * time.Hour, 1000: 6 * time.Hour,
	} {
		if got := pause(refusals); got != want {
			t.Errorf("pause(%d) = %v, want %v", refusals, got, want)
		}
	}
}

func TestBlockGrowsWithRefusalsInARow(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	first := service.Block(key("", ""), "busy", "rate_limit", 0)
	if !first.Equal(now.Add(time.Minute)) {
		t.Fatalf("first = %v", first)
	}
	// A request that was already on its way is the same refusal.
	now = now.Add(10 * time.Second)
	if again := service.Block(key("", ""), "busy", "rate_limit", 0); !again.Equal(first) {
		t.Fatalf("a parallel refusal moved the end to %v", again)
	}
	now = first.Add(time.Second)
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("the key must serve again after the pause")
	}
	if second := service.Block(key("", ""), "busy", "rate_limit", 0); !second.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("second = %v", second)
	}
	now = now.Add(3 * time.Minute)
	consume(t, service, Request{})
	if fresh := service.Block(key("", ""), "busy", "rate_limit", 0); !fresh.Equal(now.Add(time.Minute)) {
		t.Fatalf("a served request must start the pause over: %v", fresh)
	}
	// Nobody tried for longer than the longest pause: the refusal is not in
	// a row with the last one.
	now = now.Add(time.Minute + longestPause)
	if err := service.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if later := service.Block(key("", ""), "busy", "rate_limit", 0); !later.Equal(now.Add(time.Minute)) {
		t.Fatalf("later = %v", later)
	}
}

func TestBlockNeverShortensALongerOne(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	long := service.Block(key("", ""), "arrears", "payment_required", time.Hour)
	if got := service.Block(key("", ""), "rate limited", "rate_limit", time.Minute); !got.Equal(long) {
		t.Fatalf("until = %v, want %v", got, long)
	}
	if blocks := service.Blocks("groq", "key-a"); len(blocks) != 1 || blocks[0].Reason != "arrears" || blocks[0].Code != "payment_required" {
		t.Fatalf("blocks = %+v", blocks)
	}
	if got := service.Block(key("", ""), "banned", "permission_denied", 2*time.Hour); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("a longer block must win: %v", got)
	}
}

func TestClosedAnswersPerScopeAndNamesTheLastToEnd(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	service.Block(key("llama", ""), "no access", "permission_denied", time.Hour)
	service.Block(key("", "family"), "busy", "rate_limit", time.Hour)
	for _, test := range []struct {
		model, group string
		closed       bool
	}{{"llama", "", true}, {"other", "", false}, {"other", "family", true}, {"", "", false}} {
		if got := service.Closed("groq", "key-a", test.model, test.group) != nil; got != test.closed {
			t.Errorf("closed(%q, %q) = %v", test.model, test.group, got)
		}
	}
	resets := now.Add(2 * time.Hour)
	observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: number(5), Remaining: number(0), ResetsAt: &resets})
	if closure := service.Closed("groq", "key-a", "llama", ""); closure.Meter != "daily" || !closure.Until.Equal(resets) {
		t.Fatalf("closure = %+v, want the meter that ends last", closure)
	}
	service.Block(key("", ""), "rejected", "authentication_error", 3*time.Hour)
	if closure := service.Closed("groq", "key-a", "llama", ""); closure.Meter != "" || closure.Reason != "rejected" || closure.Code != "authentication_error" {
		t.Fatalf("closure = %+v, want the block that ends last", closure)
	}
	if blocks := service.Blocks("groq", "key-a"); len(blocks) != 3 || blocks[0].Reason != "rejected" {
		t.Fatalf("blocks = %+v, want the whole key first", blocks)
	}
}

func TestUnblockKeepsMetersAndForgetDropsBoth(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	close := func() {
		observe(t, service, "credits", "", luaplugin.MeterObservation{Exhausted: true})
		service.Block(key("", ""), "rejected", "authentication_error", 0)
	}
	close()
	service.Unblock("groq", "key-a")
	if closure := service.Closed("groq", "key-a", "", ""); len(service.Blocks("groq", "key-a")) != 0 || closure == nil || closure.Meter != "credits" {
		t.Fatalf("closure after unblock = %+v", closure)
	}
	close()
	if err := service.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.ForgetCredentials(ctx, []string{"key-a"}); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "", "") != nil {
		t.Fatal("a forgotten credential must serve")
	}
	states, err := query.Count[record.MeterState](ctx, service.database.Cache)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := query.Count[record.CredentialBlock](ctx, service.database.Cache)
	if err != nil || states != 0 || blocks != 0 {
		t.Fatalf("stored states = %d, blocks = %d, %v", states, blocks, err)
	}
}

func TestUnblockModelRemovesOnlyTargetModel(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	service.Block(key("", ""), "rejected", "authentication_error", time.Hour)
	service.Block(key("alpha", ""), "gone", "model_not_found", time.Hour)
	service.Block(key("beta", ""), "rate limited", "rate_limit", time.Hour)
	service.UnblockModel("groq", "key-a", "alpha")
	blocks := service.Blocks("groq", "key-a")
	if len(blocks) != 2 || blocks[0].Model != "" || blocks[1].Model != "beta" {
		t.Fatalf("blocks after UnblockModel = %+v", blocks)
	}
}

func TestBlocksSurviveARestartAndStayOutOfTheHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	service.Block(key("", ""), "busy", "rate_limit", 0)
	until := service.Block(key("llama", ""), "no access", "permission_denied", time.Hour)
	if err := service.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	samples, err := query.Count[record.MeterSample](ctx, service.database.Cache)
	if err != nil || samples != 0 {
		t.Fatalf("samples = %d, %v", samples, err)
	}

	reloaded := New(service.database, service.definitions, service.rates, nil)
	reloaded.now = service.now
	reloaded.SetCalendar(service.calendar)
	if err := reloaded.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if closure := reloaded.Closed("groq", "key-a", "llama", ""); closure == nil || closure.Reason != "no access" || closure.Code != "permission_denied" || !closure.Until.Equal(until) {
		t.Fatalf("closure after a restart = %+v", closure)
	}
	now = now.Add(2 * time.Minute)
	if second := reloaded.Block(key("", ""), "busy", "rate_limit", 0); !second.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("the refusals in a row must survive a restart: %v", second)
	}

	now = now.Add(24 * time.Hour)
	if err := reloaded.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := query.Count[record.CredentialBlock](ctx, service.database.Cache); err != nil || rows != 0 {
		t.Fatalf("ended blocks stay stored: %d, %v", rows, err)
	}
}

func TestMeterWithoutAResetPausesLikeABlock(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	refuse := func(want time.Duration) {
		t.Helper()
		observe(t, service, "balance", "", luaplugin.MeterObservation{Exhausted: true})
		if closure := service.Closed("groq", "key-a", "llama", ""); closure == nil || !closure.Until.Equal(now.Add(want)) {
			t.Fatalf("closure = %+v, want %v", closure, want)
		}
	}
	refuse(time.Minute)
	now = now.Add(30 * time.Second)
	refuse(30 * time.Second)
	now = now.Add(time.Minute)
	refuse(2 * time.Minute)
	now = now.Add(3 * time.Minute)
	consume(t, service, Request{})
	refuse(time.Minute)
	// The upstream names the end after all.
	resets := now.Add(24 * time.Hour)
	observe(t, service, "balance", "", luaplugin.MeterObservation{Exhausted: true, ResetsAt: &resets})
	if closure := service.Closed("groq", "key-a", "llama", ""); !closure.Until.Equal(resets) {
		t.Fatalf("closure = %+v, want the reset", closure)
	}
	observe(t, service, "balance", "", luaplugin.MeterObservation{Remaining: number(5)})
	if closure := service.Closed("groq", "key-a", "llama", ""); closure != nil {
		t.Fatalf("a top-up must open the key: %+v", closure)
	}
}

func TestRefusalInSpiteOfOverageCloses(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, true)
	resets := now.Add(90 * time.Second)
	empty := luaplugin.MeterObservation{Limit: number(10), Used: number(12), ResetsAt: &resets}
	refused := empty
	refused.Exhausted = true

	observe(t, service, "credits", "", empty)
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("an empty reading must not close a meter with overage")
	}
	observe(t, service, "credits", "", refused)
	closure := service.Closed("groq", "key-a", "llama", "")
	if closure == nil || !closure.Until.Equal(now.Add(time.Minute)) {
		t.Fatalf("closure = %+v, want the first pause", closure)
	}
	observe(t, service, "credits", "", empty)
	if service.Closed("groq", "key-a", "llama", "") == nil {
		t.Fatal("an empty reading must not open a refused meter")
	}
	now = now.Add(61 * time.Second)
	observe(t, service, "credits", "", refused)
	if closure := service.Closed("groq", "key-a", "llama", ""); closure == nil || !closure.Until.Equal(resets) {
		t.Fatalf("closure = %+v, want no longer than the reset", closure)
	}
}
