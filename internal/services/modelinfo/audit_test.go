package modelinfo

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

type panicOnSecondAdapter struct {
	*testutil.MockAdapter
	started chan struct{}
	release chan struct{}
}

func (p *panicOnSecondAdapter) GetModelInfos(ctx context.Context, _ *models.Credential, _ map[string]any) ([]models.ModelInfo, error) {
	select {
	case <-p.started:
	default:
		close(p.started)
	}
	<-p.release
	return []models.ModelInfo{{Name: "m1"}}, nil
}

func TestGetModelInfosWaiterRespectsContextCancel(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()

	providerService := provider.NewGorm(database)
	adapter := &panicOnSecondAdapter{
		MockAdapter: testutil.NewMockAdapter("mock"),
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	providerService.RegisterGoAdapter(adapter)
	if _, err := providerService.Create(ctx, provider.CreateOptions{
		Name:    "Mock",
		TypeKey: "mock",
		Config:  map[string]any{provider.ModelsAutoSyncKey: true},
	}); err != nil {
		t.Fatalf("create provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	service := NewGorm(database, providerService, credentialService, time.Hour)

	var waitGroup sync.WaitGroup
	waitGroup.Add(1)
	go func() {
		defer waitGroup.Done()
		_, _ = service.GetModelInfos(ctx, "mock")
	}()

	<-adapter.started

	waiterCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := service.GetModelInfos(waiterCtx, "mock")
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected waiter context error, got nil")
		}
	case <-time.After(time.Second):
		close(adapter.release)
		waitGroup.Wait()
		t.Fatal("waiter ignored context cancellation")
	}

	close(adapter.release)
	waitGroup.Wait()
}
