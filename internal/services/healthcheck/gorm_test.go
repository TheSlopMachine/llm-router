package healthcheck

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	stdErrors "errors"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/repository"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// fakeLua is a scripted PluginTests: a status per credential, a call
// counter, and an optional gate that holds tests open.
type fakeLua struct {
	handlers       map[string]bool
	cooldown       time.Duration
	status         map[string]string
	failure        error
	calls          atomic.Int32
	releaseChannel chan struct{}
}

func (f *fakeLua) HasHandler(typeKey, handler string) bool {
	return f.handlers[typeKey+"/"+handler]
}

func (f *fakeLua) HealthCooldown(typeKey string) time.Duration {
	return f.cooldown
}

func (f *fakeLua) TestCredential(ctx context.Context, providerID, typeKey string, credential *models.Credential) (luaplugin.TestResult, error) {
	f.calls.Add(1)
	if f.releaseChannel != nil {
		select {
		case <-f.releaseChannel:
		case <-ctx.Done():
		}
	}
	if f.failure != nil {
		return luaplugin.TestResult{}, f.failure
	}
	if status, ok := f.status[credential.ID]; ok {
		return luaplugin.TestResult{Status: status}, nil
	}
	return luaplugin.TestResult{Status: luaplugin.TestHealthy}, nil
}

// fakeCredentials is an in-memory CredentialStore.
type fakeCredentials struct {
	mu          sync.Mutex
	credentials map[string]*models.Credential
}

func (f *fakeCredentials) Get(_ context.Context, id string) (*models.Credential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	credential := f.credentials[id]
	if credential == nil {
		return nil, apierrors.NewNotFoundError("credential", id)
	}
	snapshot := *credential
	return &snapshot, nil
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testutil.Eventually(t, 5*time.Second, condition, what)
}

// seedHealthParents inserts the provider and credential rows the tests
// reference.
func seedHealthParents(t *testing.T, ctx context.Context, service *GormService, credentialIDs ...string) {
	t.Helper()
	now := time.Now().UTC()
	providers := repository.NewGormRepository[record.ProviderInstance](service.database.Handle, "id")
	if err := providers.Upsert(ctx, record.ProviderInstance{ID: "p", Name: "p", TypeKey: "custom", Settings: map[string]any{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	credentials := repository.NewGormRepository[record.Credential](service.database.Handle, "id")
	for _, id := range credentialIDs {
		if err := credentials.Upsert(ctx, record.Credential{ID: id, ProviderID: "p", Data: map[string]any{}, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("seed credential %s: %v", id, err)
		}
	}
}

func healthGormStack(t *testing.T, lua *fakeLua, credentialIDs ...string) *GormService {
	t.Helper()
	credentials := &fakeCredentials{credentials: map[string]*models.Credential{}}
	for _, id := range credentialIDs {
		credentials.credentials[id] = &models.Credential{ID: id, ProviderID: "p"}
	}
	service := NewGormService(testutil.SetupTestSQLite(t), lua, credentials)
	seedHealthParents(t, context.Background(), service, credentialIDs...)
	return service
}

func stampedStatus(service *GormService, id string) string {
	entry, err := service.Get(context.Background(), id)
	if err != nil {
		return ""
	}
	return entry.LastStatus
}

func TestSuspectFailedStampsTheStatus(t *testing.T) {
	for id, status := range map[string]string{
		"c1": luaplugin.TestUnhealthy,
		"c2": luaplugin.TestLimited,
		"c3": luaplugin.TestHealthy,
	} {
		lua := &fakeLua{
			handlers: map[string]bool{"t/test_credential": true},
			cooldown: time.Minute,
			status:   map[string]string{id: status},
		}
		service := healthGormStack(t, lua, id)
		service.SuspectFailed("plug", "t", id)
		waitFor(t, "stamped "+status, func() bool { return stampedStatus(service, id) == status })
		if lua.calls.Load() != 1 {
			t.Fatalf("tests = %d, want 1", lua.calls.Load())
		}
	}
}

func TestSuspectFailedStampsUnknownOnFailure(t *testing.T) {
	lua := &fakeLua{
		handlers: map[string]bool{"t/test_credential": true},
		cooldown: time.Minute,
		failure:  stdErrors.New("plugin crashed"),
	}
	service := healthGormStack(t, lua, "c1")
	service.SuspectFailed("plug", "t", "c1")
	waitFor(t, "stamped unknown", func() bool { return stampedStatus(service, "c1") == luaplugin.TestUnknown })
}

func TestSuspectFailedCooldownBounds(t *testing.T) {
	lua := &fakeLua{handlers: map[string]bool{"t/test_credential": true}, cooldown: time.Hour}
	service := healthGormStack(t, lua, "c1")
	service.SuspectFailed("plug", "t", "c1")
	waitFor(t, "first stamp", func() bool { return stampedStatus(service, "c1") != "" })
	service.SuspectFailed("plug", "t", "c1")
	time.Sleep(50 * time.Millisecond)
	if got := lua.calls.Load(); got != 1 {
		t.Fatalf("cooldown must bound tests, got %d", got)
	}
}

func TestSuspectFailedSkipsProvidersWithoutATest(t *testing.T) {
	lua := &fakeLua{handlers: map[string]bool{}, cooldown: time.Minute}
	service := healthGormStack(t, lua, "c1")
	service.SuspectFailed("plug", "t", "c1")
	time.Sleep(50 * time.Millisecond)
	if got := lua.calls.Load(); got != 0 {
		t.Fatalf("types without test_credential must never test, got %d", got)
	}
}

func TestSuspectFailedCoalesces(t *testing.T) {
	lua := &fakeLua{
		handlers:       map[string]bool{"t/test_credential": true},
		cooldown:       time.Minute,
		releaseChannel: make(chan struct{}),
	}
	service := healthGormStack(t, lua, "c1")
	service.SuspectFailed("plug", "t", "c1")
	waitFor(t, "test start", func() bool { return lua.calls.Load() == 1 })
	service.SuspectFailed("plug", "t", "c1")
	service.SuspectFailed("plug", "t", "c1")
	close(lua.releaseChannel)
	waitFor(t, "test end", func() bool {
		service.mu.Lock()
		defer service.mu.Unlock()
		return !service.inflight["c1"]
	})
	if got := lua.calls.Load(); got != 1 {
		t.Fatalf("concurrent suspects must coalesce, got %d tests", got)
	}
}

func TestGetMissReturnsNotFound(t *testing.T) {
	service := healthGormStack(t, &fakeLua{}, "c1")
	if _, err := service.Get(context.Background(), "c-missing"); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("error is %v, want not found sentinel", err)
	}
}

func TestStampOverwritesAndKeepsSoftReferences(t *testing.T) {
	service := healthGormStack(t, &fakeLua{}, "c1")
	before := time.Now().UTC()
	if err := service.Stamp(context.Background(), "c1", luaplugin.TestHealthy); err != nil {
		t.Fatalf("stamp healthy: %v", err)
	}
	if err := service.Stamp(context.Background(), "c1", luaplugin.TestUnhealthy); err != nil {
		t.Fatalf("stamp unhealthy: %v", err)
	}
	got, err := service.Get(context.Background(), "c1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.LastStatus != luaplugin.TestUnhealthy || got.LastCheckAt.Before(before) {
		t.Fatalf("record = %+v", got)
	}
	// Health rows reference credentials softly across files.
	if err := service.Stamp(context.Background(), "c-missing", luaplugin.TestHealthy); err != nil {
		t.Fatalf("stamp missing credential: %v", err)
	}
	if err := service.Stamp(context.Background(), "", luaplugin.TestHealthy); err == nil {
		t.Fatal("empty credential id succeeded, want id required error")
	}
}
