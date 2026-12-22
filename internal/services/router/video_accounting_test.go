package router

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

// videoAccounts collects the metric events of priced videos.
type videoAccounts struct{ events []models.MetricEvent }

func (accounts *videoAccounts) RecordRequest(event models.MetricEvent) {
	accounts.events = append(accounts.events, event)
}

func (accounts *videoAccounts) PeekCard(_ context.Context, _, modelName string) (models.ModelInfo, bool) {
	second := 0.05
	return models.ModelInfo{Name: modelName, Pricing: &models.ModelPricing{Second: &second}}, true
}

func TestVideoIsChargedOnceWhenItFinishes(t *testing.T) {
	service, _, _, providerID := setupLuaRouter(t, mockplugin.VideoPending())
	accounts := &videoAccounts{}
	recorder := accounting.New(accounting.Dependencies{
		Metrics: accounts, Cards: accounts, Logger: slog.Default(),
		Catalog: func(string) *models.ModelPricing { return nil },
	})
	request := func(run func(ctx context.Context)) int64 {
		ctx := accounting.WithReport(context.Background())
		run(ctx)
		before := len(accounts.events)
		recorder.Record(ctx, models.MetricEvent{Timestamp: time.Now()}, nil)
		var charged int64
		for _, event := range accounts.events[before:] {
			charged += event.Amounts.ChargeMicroUSD
		}
		return charged
	}

	var jobID string
	charged := request(func(ctx context.Context) {
		submission, err := service.SubmitVideo(ctx, &models.VideoGenerationRequest{
			Model: models.ModelId(providerID + "/video"), Prompt: "a cat", Duration: 8,
		}, nil)
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
		jobID = submission.ID
	})
	if charged != 0 {
		t.Fatalf("a pending video was charged %d", charged)
	}
	poll := func(ctx context.Context) {
		if _, err := service.PollVideo(ctx, jobID, nil); err != nil {
			t.Fatalf("poll: %v", err)
		}
	}
	if charged = request(poll); charged != 400_000 {
		t.Fatalf("a finished video of 8 s was charged %d, want 400000", charged)
	}
	if charged = request(poll); charged != 0 {
		t.Fatalf("a second poll was charged %d", charged)
	}
}
