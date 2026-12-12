package provider

import (
	"context"
	"io"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// MemberRouter routes one request to one model in a single pass. It is
// implemented by the router service. Virtual models fan out to their members
// through it instead of holding a concrete router dependency, breaking the
// provider → router → provider construction cycle.
type MemberRouter interface {
	Complete(ctx context.Context, request *models.ChatCompletionRequest, grant *models.Grant) (*models.ChatCompletionResponse, error)
	CompleteStream(ctx context.Context, request *models.ChatCompletionRequest, w io.Writer, grant *models.Grant) error
	Transcribe(ctx context.Context, request *models.TranscriptionRequest, grant *models.Grant) (*models.TranscriptionResponse, error)
	Speech(ctx context.Context, request *models.SpeechRequest, grant *models.Grant) (*models.SpeechResponse, error)
	GenerateImage(ctx context.Context, request *models.ImageGenerationRequest, grant *models.Grant) (*models.ImageGenerationResponse, error)
	Embed(ctx context.Context, request *models.EmbeddingsRequest, grant *models.Grant) (*models.EmbeddingsResponse, error)
	Moderate(ctx context.Context, request *models.ModerationRequest, grant *models.Grant) (*models.ModerationResponse, error)
	// SubmitVideo routes one video generation submit and persists the
	// router-side job row.
	SubmitVideo(ctx context.Context, request *models.VideoGenerationRequest, grant *models.Grant) (*models.VideoGenerationResponse, error)
}
