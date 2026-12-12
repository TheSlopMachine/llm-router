// Package network implements the backend of network-backed provider rows:
// provider ids that network peers offer and this router does not serve
// itself. The router runs their requests on peer offers only (the pool step
// in internal/services/router), so no request method here runs one. The
// adapter declares every capability so capability checks leave the verdict
// to the peers.
package network

import (
	"context"
	"fmt"
	"io"
	"net/http"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// Adapter implements provider.GoAdapter for network-backed rows.
type Adapter struct{}

// New builds the adapter.
func New() *Adapter {
	return &Adapter{}
}

// errNoLocalCapacity answers a request that reached a network-backed row
// outside the pool: the router never routes one here.
func errNoLocalCapacity() error {
	return &models.ProviderError{StatusCode: http.StatusServiceUnavailable, Code: apierrors.CodeModelUnavailable, Message: "This provider runs only on network nodes."}
}

// TypeKey names the network-backed provider type.
func (a *Adapter) TypeKey() string { return provider.TypeNetwork }

// ValidateCredentials refuses credentials: network-backed rows hold none.
func (a *Adapter) ValidateCredentials(map[string]any) error {
	return fmt.Errorf("network-backed providers hold no credentials: %w", apierrors.ErrInvalidInput)
}

// NeedsRefresh reports that network-backed rows refresh nothing.
func (a *Adapter) NeedsRefresh(*models.Credential) bool { return false }

// RefreshCredential refuses: network-backed rows hold no credentials.
func (a *Adapter) RefreshCredential(context.Context, *models.Credential) (map[string]any, error) {
	return nil, provider.ErrNotRefreshable
}

// GetModelInfos lists no local models: the merged model views list what
// peers offer.
func (a *Adapter) GetModelInfos(context.Context, *models.Credential, map[string]any) ([]models.ModelInfo, error) {
	return []models.ModelInfo{}, nil
}

// Complete refuses: requests run on peer offers.
func (a *Adapter) Complete(context.Context, []*models.Credential, *models.ChatCompletionRequest, map[string]any) (*models.ChatCompletionResponse, error) {
	return nil, errNoLocalCapacity()
}

// CompleteStream refuses: requests run on peer offers.
func (a *Adapter) CompleteStream(context.Context, []*models.Credential, *models.ChatCompletionRequest, io.Writer, map[string]any) error {
	return errNoLocalCapacity()
}

// Embed refuses: requests run on peer offers.
func (a *Adapter) Embed(context.Context, []*models.Credential, *models.EmbeddingsRequest, map[string]any) (*models.EmbeddingsResponse, error) {
	return nil, errNoLocalCapacity()
}

// Moderate refuses: requests run on peer offers.
func (a *Adapter) Moderate(context.Context, []*models.Credential, *models.ModerationRequest, map[string]any) (*models.ModerationResponse, error) {
	return nil, errNoLocalCapacity()
}

// GenerateImage refuses: requests run on peer offers.
func (a *Adapter) GenerateImage(context.Context, []*models.Credential, *models.ImageGenerationRequest, map[string]any) (*models.ImageGenerationResponse, error) {
	return nil, errNoLocalCapacity()
}

// Transcribe refuses: requests run on peer offers.
func (a *Adapter) Transcribe(context.Context, []*models.Credential, *models.TranscriptionRequest, map[string]any) (*models.TranscriptionResponse, error) {
	return nil, errNoLocalCapacity()
}

// Speech refuses: requests run on peer offers.
func (a *Adapter) Speech(context.Context, []*models.Credential, *models.SpeechRequest, map[string]any) (*models.SpeechResponse, error) {
	return nil, errNoLocalCapacity()
}

// SubmitVideo refuses: requests run on peer offers.
func (a *Adapter) SubmitVideo(context.Context, []*models.Credential, *models.VideoGenerationRequest, map[string]any) (*models.VideoGenerationResponse, error) {
	return nil, errNoLocalCapacity()
}

// PollVideo refuses: polls run on the pinned peer offer.
func (a *Adapter) PollVideo(context.Context, []*models.Credential, models.ModelId, string, map[string]any) (*models.VideoGenerationResponse, error) {
	return nil, errNoLocalCapacity()
}

// VideoContent refuses: downloads run on the pinned peer offer.
func (a *Adapter) VideoContent(context.Context, []*models.Credential, models.ModelId, string, int, map[string]any) (*models.VideoContentResponse, error) {
	return nil, errNoLocalCapacity()
}
