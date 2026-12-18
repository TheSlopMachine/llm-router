package luaplugin

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestTakeStorageSQLiteAtomicallyPopsLiveEntry(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	ctx := context.Background()

	if err := service.SetStorageSQLite(ctx, "_router", "_dialogue_session", "prefix-1", `{"session_id":"abc"}`, 15*time.Minute); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	value, remaining, found, err := service.TakeStorageSQLite(ctx, "_router", "_dialogue_session", "prefix-1")
	if err != nil {
		t.Fatalf("take storage: %v", err)
	}
	if !found || value != `{"session_id":"abc"}` || remaining <= 14*time.Minute {
		t.Fatalf("unexpected take result: value=%v remaining=%v found=%v", value, remaining, found)
	}
	_, _, foundAgain, err := service.TakeStorageSQLite(ctx, "_router", "_dialogue_session", "prefix-1")
	if err != nil {
		t.Fatalf("second take: %v", err)
	}
	if foundAgain {
		t.Fatal("second take must miss after atomic pop")
	}
	readBack, err := service.GetStorageSQLite(ctx, "_router", "_dialogue_session", "prefix-1")
	if err != nil || readBack != nil {
		t.Fatalf("get after take = (%v, %v), want (nil, nil)", readBack, err)
	}
}

func TestPrioritizeCredentialsOrdersSessionThenStickyThenRest(t *testing.T) {
	service := &Service{}
	service.setStickyCredential("openrouter", "model-x", "cred-3")

	tracker := dialogue.NewTracker(nil, nil)
	session := tracker.Acquire(context.Background(), "session-one", nil)
	session.SetCredential("openrouter", "cred-2")

	ctx := &executionContext{
		providerID:          "openrouter",
		model:               "openrouter/model-x",
		session:             session,
		stickyCredentialGet: service.getStickyCredential,
	}
	usable := []*models.Credential{
		{ID: "cred-1"},
		{ID: "cred-2"},
		{ID: "cred-3"},
		{ID: "cred-4"},
	}
	ordered := prioritizeCredentials(usable, ctx)
	got := []string{ordered[0].ID, ordered[1].ID, ordered[2].ID, ordered[3].ID}
	want := []string{"cred-2", "cred-3", "cred-1", "cred-4"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ordered = %v, want %v", got, want)
		}
	}

	service.clearStickyCredential("openrouter", "cred-3")
	if sticky := service.getStickyCredential("openrouter", "model-x"); sticky != "" {
		t.Fatalf("expected cleared sticky credential, got %q", sticky)
	}
}

func TestRequestTableWithSessionSetsSessionID(t *testing.T) {
	state := newSandboxState(&executionContext{})
	defer state.Close()

	table := requestTableWithSession(state, &models.ChatCompletionRequest{
		Model:    "openrouter/openai/gpt-4o-mini",
		Messages: []models.ChatMessage{{Role: "user", Content: "hi"}},
	}, "11111111-2222-4333-8444-555555555555")
	if got := table.RawGetString("session_id").String(); got != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("session_id = %q, want uuid", got)
	}
}
