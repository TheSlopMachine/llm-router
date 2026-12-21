package maintenance

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

type blockingJobs struct {
	jobs    map[string]luaplugin.JobDescriptor
	started chan string
	release chan struct{}
}

func (b *blockingJobs) Jobs(typeKey string) map[string]luaplugin.JobDescriptor { return b.jobs }

func (b *blockingJobs) RunJob(ctx context.Context, typeKey, jobName, reason, providerID string, providerConfig map[string]any) error {
	b.started <- providerID + ":" + jobName
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil
}

type staticProviderSource struct {
	instances []*models.ProviderInstance
}

func (s *staticProviderSource) Get(ctx context.Context, id string) (*models.ProviderInstance, error) {
	for _, instance := range s.instances {
		if instance.ID == id {
			return instance, nil
		}
	}
	return nil, nil
}

func (s *staticProviderSource) List(ctx context.Context) ([]*models.ProviderInstance, error) {
	return s.instances, nil
}

func TestRunDueJobsReleasesRemainingTasksOnCancel(t *testing.T) {
	instances := make([]*models.ProviderInstance, 0, maxJobWorkers+3)
	for i := 0; i < maxJobWorkers+3; i++ {
		instances = append(instances, &models.ProviderInstance{
			ID:      string(rune('a' + i)),
			TypeKey: "mock",
		})
	}
	backend := &blockingJobs{
		jobs:    map[string]luaplugin.JobDescriptor{"sync": {Every: time.Minute}},
		started: make(chan string, maxJobWorkers+3),
		release: make(chan struct{}),
	}
	service := NewGormService(backend, &staticProviderSource{instances: instances}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		service.runDueJobs(ctx, false)
		close(done)
	}()

	for i := 0; i < maxJobWorkers; i++ {
		<-backend.started
	}
	cancel()
	close(backend.release)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runDueJobs did not finish after cancel")
	}

	service.mutex.Lock()
	stuck := len(service.running)
	service.mutex.Unlock()
	if stuck != 0 {
		t.Fatalf("expected 0 tasks stuck in running map after cancel, got %d", stuck)
	}
}
