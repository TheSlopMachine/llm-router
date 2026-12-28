package virtual

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// fakeMemberRouter is a minimal provider.MemberRouter for exercising the
// fall-through loop without a real router service: succeedAt is the model
// whose attempt succeeds (empty = every attempt fails).
type fakeMemberRouter struct {
	succeedAt string
	attempted []string
}

// attempt records one member call and answers it with response or a failure.
func attempt[Response any](f *fakeMemberRouter, model models.ModelId, response Response) (Response, error) {
	f.attempted = append(f.attempted, model.String())
	if model.String() == f.succeedAt {
		return response, nil
	}
	var empty Response
	return empty, fmt.Errorf("fake failure for %s", model)
}

func (f *fakeMemberRouter) Complete(_ context.Context, request *models.ChatCompletionRequest, _ *models.Grant) (*models.ChatCompletionResponse, error) {
	return attempt(f, request.Model, &models.ChatCompletionResponse{})
}

func (f *fakeMemberRouter) CompleteStream(_ context.Context, request *models.ChatCompletionRequest, _ io.Writer, _ *models.Grant) error {
	_, err := attempt(f, request.Model, struct{}{})
	return err
}

func (f *fakeMemberRouter) Transcribe(_ context.Context, request *models.TranscriptionRequest, _ *models.Grant) (*models.TranscriptionResponse, error) {
	return attempt(f, request.Model, &models.TranscriptionResponse{})
}

func (f *fakeMemberRouter) Speech(_ context.Context, request *models.SpeechRequest, _ *models.Grant) (*models.SpeechResponse, error) {
	return attempt(f, request.Model, &models.SpeechResponse{})
}

func (f *fakeMemberRouter) GenerateImage(_ context.Context, request *models.ImageGenerationRequest, _ *models.Grant) (*models.ImageGenerationResponse, error) {
	return attempt(f, request.Model, &models.ImageGenerationResponse{})
}

func (f *fakeMemberRouter) Embed(_ context.Context, request *models.EmbeddingsRequest, _ *models.Grant) (*models.EmbeddingsResponse, error) {
	return attempt(f, request.Model, &models.EmbeddingsResponse{})
}

func (f *fakeMemberRouter) Moderate(_ context.Context, request *models.ModerationRequest, _ *models.Grant) (*models.ModerationResponse, error) {
	return attempt(f, request.Model, &models.ModerationResponse{})
}

func (f *fakeMemberRouter) SubmitVideo(_ context.Context, request *models.VideoGenerationRequest, _ *models.Grant) (*models.VideoGenerationResponse, error) {
	return attempt(f, request.Model, &models.VideoGenerationResponse{ID: "job-1", PollingURL: "/v1/videos/job-1", Status: models.VideoStatusCompleted})
}

func newVirtualModelStack(t *testing.T) *virtual.GormService {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providerService := provider.NewGorm(database)
	credentialService := credential.NewGorm(database, providerService)
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	virtualService := virtual.NewGorm(database, providerService, modelInfoService)
	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Demo", TypeKey: "demo"}); err != nil {
		t.Fatalf("seed demo provider: %v", err)
	}
	return virtualService
}

func TestComplete_FallsThroughInListOrder(t *testing.T) {
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "Fallback",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
			{ModelID: "demo/model-c"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
	adapter := New(fake, virtualService, nil)
	request := &models.ChatCompletionRequest{Model: models.ModelId("virtual/" + virtualModel.ID)}
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(fake.attempted) != 2 || fake.attempted[0] != "demo/model-a" || fake.attempted[1] != "demo/model-b" {
		t.Fatalf("attempted = %v, want [demo/model-a demo/model-b] (list order, model-c never reached)", fake.attempted)
	}
}

func TestComplete_SticksToWinnerAndFallsThroughFromTopOnFailure(t *testing.T) {
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "StickyFallback",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
			{ModelID: "demo/model-c"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
	adapter := New(fake, virtualService, nil)
	request := &models.ChatCompletionRequest{Model: models.ModelId("virtual/" + virtualModel.ID)}

	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("first complete: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/model-a", "demo/model-b"}) {
		t.Fatalf("first attempt = %v, want [demo/model-a demo/model-b]", fake.attempted)
	}

	// Second call starts straight at sticky member model-b.
	fake.attempted = nil
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("second complete: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/model-b"}) {
		t.Fatalf("second attempt = %v, want [demo/model-b]", fake.attempted)
	}

	// When model-b fails, fall-through restarts from model-a and promotes it.
	fake.attempted = nil
	fake.succeedAt = "demo/model-a"
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("third complete: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/model-b", "demo/model-a"}) {
		t.Fatalf("third attempt = %v, want [demo/model-b demo/model-a]", fake.attempted)
	}

	fake.attempted = nil
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("fourth complete: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/model-a"}) {
		t.Fatalf("fourth attempt = %v, want [demo/model-a]", fake.attempted)
	}
}

func TestComplete_VirtualModelVersionInvalidatesStickyMember(t *testing.T) {
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "VersionedSticky",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
	adapter := New(fake, virtualService, nil)
	request := &models.ChatCompletionRequest{Model: models.ModelId("virtual/" + virtualModel.ID)}
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("first complete: %v", err)
	}

	// Updating the virtual model bumps Version and clears sticky selection.
	virtualModel.Name = "VersionedStickyUpdated"
	if err := virtualService.Update(context.Background(), virtualModel.ID, virtualModel); err != nil {
		t.Fatalf("update virtual model: %v", err)
	}
	fake.attempted = nil
	fake.succeedAt = "demo/model-a"
	if _, err := adapter.Complete(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("post-update complete: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/model-a"}) {
		t.Fatalf("post-update attempt = %v, want [demo/model-a]", fake.attempted)
	}
	adapter.stickyMutex.RLock()
	remaining := 0
	for key := range adapter.sticky {
		if key.virtualModelID == virtualModel.ID {
			remaining++
		}
	}
	adapter.stickyMutex.RUnlock()
	if remaining != 1 {
		t.Fatalf("sticky keys after version change = %d, want 1 for the new success", remaining)
	}
	if err := virtualService.Delete(context.Background(), virtualModel.ID); err != nil {
		t.Fatalf("delete virtual model: %v", err)
	}
	adapter.ForgetModel(virtualModel.ID)
	adapter.stickyMutex.RLock()
	_, kept := adapter.sticky[stickyKey{virtualModelID: virtualModel.ID, endpoint: models.EndpointChatCompletions}]
	adapter.stickyMutex.RUnlock()
	if kept {
		t.Fatal("sticky key remains after the virtual model is deleted")
	}
}

func TestComplete_TriesEveryMemberInOrder(t *testing.T) {
	// Every member fails. All members are attempted in list order and the
	// last error surfaces: nothing is skipped or deprioritized.
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "AllFlagged",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	fake := &fakeMemberRouter{}
	adapter := New(fake, virtualService, nil)
	request := &models.ChatCompletionRequest{Model: models.ModelId("virtual/" + virtualModel.ID)}
	_, err := adapter.Complete(context.Background(), nil, request, nil)
	if err == nil {
		t.Fatal("expected an error: every member fails and none should silently succeed")
	}
	if len(fake.attempted) != 2 || fake.attempted[0] != "demo/model-a" || fake.attempted[1] != "demo/model-b" {
		t.Fatalf("attempted = %v, want [demo/model-a demo/model-b]: members tried in order", fake.attempted)
	}
}

func TestCompleteStream_FallsThroughInListOrder(t *testing.T) {
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "FallbackStream",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
	adapter := New(fake, virtualService, nil)
	request := &models.ChatCompletionRequest{Model: models.ModelId("virtual/" + virtualModel.ID)}
	var buffer bytes.Buffer
	if err := adapter.CompleteStream(context.Background(), nil, request, &buffer, nil); err != nil {
		t.Fatalf("complete stream: %v", err)
	}
	if len(fake.attempted) != 2 || fake.attempted[0] != "demo/model-a" || fake.attempted[1] != "demo/model-b" {
		t.Fatalf("attempted = %v, want [demo/model-a demo/model-b]", fake.attempted)
	}
}

// Every endpoint a virtual model serves falls through its members in list order.
func TestEveryEndpointFallsThroughInListOrder(t *testing.T) {
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "Endpoints",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	model := models.ModelId("virtual/" + virtualModel.ID)
	calls := map[string]func(context.Context, *Adapter) error{
		"transcribe": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.Transcribe(ctx, nil, &models.TranscriptionRequest{Model: model}, nil)
			return err
		},
		"speech": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.Speech(ctx, nil, &models.SpeechRequest{Model: model}, nil)
			return err
		},
		"image": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.GenerateImage(ctx, nil, &models.ImageGenerationRequest{Model: model}, nil)
			return err
		},
		"embed": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.Embed(ctx, nil, &models.EmbeddingsRequest{Model: model}, nil)
			return err
		},
		"moderate": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.Moderate(ctx, nil, &models.ModerationRequest{Model: model}, nil)
			return err
		},
		"video": func(ctx context.Context, adapter *Adapter) error {
			_, err := adapter.SubmitVideo(ctx, nil, &models.VideoGenerationRequest{Model: model}, nil)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
			if err := call(context.Background(), New(fake, virtualService, nil)); err != nil {
				t.Fatalf("call: %v", err)
			}
			if len(fake.attempted) != 2 || fake.attempted[0] != "demo/model-a" || fake.attempted[1] != "demo/model-b" {
				t.Fatalf("attempted = %v, want [demo/model-a demo/model-b]", fake.attempted)
			}
		})
	}
}

// newSizedVirtualModel creates a virtual model over demo members with known
// context windows: small (100 tokens), large (1000 tokens) and unlisted
// (unknown window), in the given order.
func newSizedVirtualModel(t *testing.T, instruction string, members ...string) (*virtual.GormService, models.ModelId) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providerService := provider.NewGorm(database)
	providerService.RegisterGoAdapter(testutil.NewMockAdapter("demo").WithModelInfos([]models.ModelInfo{
		{Name: "small", ContextWindow: 100},
		{Name: "large", ContextWindow: 1000},
	}))
	credentialService := credential.NewGorm(database, providerService)
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	virtualService := virtual.NewGorm(database, providerService, modelInfoService)
	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Demo", TypeKey: "demo"}); err != nil {
		t.Fatalf("seed demo provider: %v", err)
	}
	if _, err := modelInfoService.GetModelInfos(ctx, "demo"); err != nil {
		t.Fatalf("warm model cache: %v", err)
	}
	virtualModel := &models.VirtualModel{Name: "Sized", Instruction: instruction}
	for _, member := range members {
		virtualModel.Models = append(virtualModel.Models, models.VirtualModelEntry{ModelID: models.ModelId("demo/" + member)})
	}
	if err := virtualService.Create(ctx, virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	return virtualService, models.ModelId("virtual/" + virtualModel.ID)
}

// Members whose context window is smaller than the request are skipped.
func TestComplete_SkipsMembersBelowRequestSize(t *testing.T) {
	text := func(tokens int) string { return strings.Repeat("abcd", tokens) }
	cases := []struct {
		name        string
		instruction string
		message     string
		members     []string
		succeedAt   string
		attempted   []string
	}{
		{name: "fits first", message: text(50), members: []string{"small", "large"}, succeedAt: "demo/small", attempted: []string{"demo/small"}},
		{name: "skips small", message: text(500), members: []string{"small", "large"}, succeedAt: "demo/large", attempted: []string{"demo/large"}},
		{name: "unknown window is tried", message: text(5000), members: []string{"small", "unlisted"}, succeedAt: "demo/unlisted", attempted: []string{"demo/unlisted"}},
		{name: "instruction counts", instruction: text(500), message: text(1), members: []string{"small", "large"}, succeedAt: "demo/large", attempted: []string{"demo/large"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			virtualService, model := newSizedVirtualModel(t, testCase.instruction, testCase.members...)
			fake := &fakeMemberRouter{succeedAt: testCase.succeedAt}
			request := &models.ChatCompletionRequest{Model: model, Messages: []models.ChatMessage{{Role: "user", Content: testCase.message}}}
			if _, err := New(fake, virtualService, nil).Complete(context.Background(), nil, request, nil); err != nil {
				t.Fatalf("complete: %v", err)
			}
			if !slices.Equal(fake.attempted, testCase.attempted) {
				t.Fatalf("attempted = %v, want %v", fake.attempted, testCase.attempted)
			}
		})
	}
}

// A request larger than every known member window fails without a member call.
func TestComplete_TooLargeForEveryMember(t *testing.T) {
	virtualService, model := newSizedVirtualModel(t, "", "small", "large")
	fake := &fakeMemberRouter{succeedAt: "demo/large"}
	request := &models.ChatCompletionRequest{Model: model, Messages: []models.ChatMessage{{Role: "user", Content: strings.Repeat("abcd", 5000)}}}
	var buffer bytes.Buffer
	err := New(fake, virtualService, nil).CompleteStream(context.Background(), nil, request, &buffer, nil)
	if !errors.Is(err, apierrors.ErrContextLengthExceeded) {
		t.Fatalf("error = %v, want ErrContextLengthExceeded", err)
	}
	if len(fake.attempted) != 0 {
		t.Fatalf("attempted = %v, want none", fake.attempted)
	}
}

// Embeddings measure the largest single input, not the sum of inputs.
func TestEmbed_MeasuresLargestInput(t *testing.T) {
	virtualService, model := newSizedVirtualModel(t, "", "small", "large")
	fake := &fakeMemberRouter{succeedAt: "demo/small"}
	request := &models.EmbeddingsRequest{Model: model, Input: []string{strings.Repeat("abcd", 80), strings.Repeat("abcd", 80)}}
	if _, err := New(fake, virtualService, nil).Embed(context.Background(), nil, request, nil); err != nil {
		t.Fatalf("embed: %v", err)
	}
	if !slices.Equal(fake.attempted, []string{"demo/small"}) {
		t.Fatalf("attempted = %v, want [demo/small]", fake.attempted)
	}
}

func TestGetModelInfosUsesVirtualModelID(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providerService := provider.NewGorm(database)
	credentialService := credential.NewGorm(database, providerService)
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, 1*time.Hour)
	virtualService := virtual.NewGorm(database, providerService, modelInfoService)

	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Demo", TypeKey: "demo"}); err != nil {
		t.Fatalf("seed demo provider: %v", err)
	}
	virtualModel := &models.VirtualModel{
		Name:   "My Helper",
		Models: []models.VirtualModelEntry{{ModelID: "demo/model-a"}},
	}
	if err := virtualService.Create(ctx, virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}

	adapter := New(nil, virtualService, nil)
	modelInfos, err := adapter.GetModelInfos(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("model infos failed: %v", err)
	}
	if len(modelInfos) != 1 {
		t.Fatalf("modelInfos: got %d, want 1", len(modelInfos))
	}
	if modelInfos[0].Name != "my-helper" {
		t.Errorf("info name: got %q, want virtual model ID %q", modelInfos[0].Name, "my-helper")
	}
	if modelInfos[0].DisplayName != "My Helper" {
		t.Errorf("display name: got %q", modelInfos[0].DisplayName)
	}
}

func TestAllNonChatEndpointsFallThroughInListOrder(t *testing.T) {
	t.Parallel()
	virtualService := newVirtualModelStack(t)
	virtualModel := &models.VirtualModel{
		Name: "MediaFallback",
		Models: []models.VirtualModelEntry{
			{ModelID: "demo/model-a"},
			{ModelID: "demo/model-b"},
			{ModelID: "demo/model-c"},
		},
	}
	if err := virtualService.Create(context.Background(), virtualModel); err != nil {
		t.Fatalf("create virtual model: %v", err)
	}
	modelID := models.ModelId("virtual/" + virtualModel.ID)
	wantAttempted := []string{"demo/model-a", "demo/model-b"}

	cases := []struct {
		name string
		call func(*Adapter) error
	}{
		{"transcribe", func(a *Adapter) error {
			_, err := a.Transcribe(context.Background(), nil, &models.TranscriptionRequest{Model: modelID}, nil)
			return err
		}},
		{"speech", func(a *Adapter) error {
			_, err := a.Speech(context.Background(), nil, &models.SpeechRequest{Model: modelID}, nil)
			return err
		}},
		{"generate image", func(a *Adapter) error {
			_, err := a.GenerateImage(context.Background(), nil, &models.ImageGenerationRequest{Model: modelID}, nil)
			return err
		}},
		{"embed", func(a *Adapter) error {
			_, err := a.Embed(context.Background(), nil, &models.EmbeddingsRequest{Model: modelID}, nil)
			return err
		}},
		{"moderate", func(a *Adapter) error {
			_, err := a.Moderate(context.Background(), nil, &models.ModerationRequest{Model: modelID}, nil)
			return err
		}},
		{"submit video", func(a *Adapter) error {
			_, err := a.SubmitVideo(context.Background(), nil, &models.VideoGenerationRequest{Model: modelID}, nil)
			return err
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeMemberRouter{succeedAt: "demo/model-b"}
			if err := testCase.call(New(fake, virtualService, nil)); err != nil {
				t.Fatalf("%s: %v", testCase.name, err)
			}
			if !slices.Equal(fake.attempted, wantAttempted) {
				t.Fatalf("attempted = %v, want %v", fake.attempted, wantAttempted)
			}
		})
	}
}
