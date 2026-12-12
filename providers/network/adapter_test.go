package network

import (
	"context"
	"errors"
	"net/http"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

func TestAdapterHoldsNoLocalCapacity(t *testing.T) {
	adapter := New()
	if adapter.TypeKey() != provider.TypeNetwork {
		t.Fatalf("TypeKey = %q, want %q", adapter.TypeKey(), provider.TypeNetwork)
	}
	if err := adapter.ValidateCredentials(map[string]any{"api_key": "x"}); !errors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("ValidateCredentials = %v, want ErrInvalidInput", err)
	}
	if adapter.NeedsRefresh(&models.Credential{}) {
		t.Fatal("NeedsRefresh = true, want false")
	}
	if _, err := adapter.RefreshCredential(context.Background(), &models.Credential{}); !errors.Is(err, provider.ErrNotRefreshable) {
		t.Fatalf("RefreshCredential = %v, want ErrNotRefreshable", err)
	}
	infos, err := adapter.GetModelInfos(context.Background(), nil, nil)
	if err != nil || len(infos) != 0 {
		t.Fatalf("GetModelInfos = %+v, %v, want no local models", infos, err)
	}
	_, err = adapter.Complete(context.Background(), nil, &models.ChatCompletionRequest{Model: "kiro/glm-5"}, nil)
	var providerErr *models.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable || providerErr.Code != apierrors.CodeModelUnavailable {
		t.Fatalf("Complete = %v, want model_unavailable", err)
	}
	var _ provider.Transcriber = adapter
	var _ provider.Speaker = adapter
	var _ provider.ImageGenerator = adapter
	var _ provider.Embedder = adapter
	var _ provider.Moderator = adapter
	var _ provider.VideoGenerator = adapter
}
