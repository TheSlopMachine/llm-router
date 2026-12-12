// Package network implements the network provider backend: a model of a
// router network runs on the ranked offers of its nodes through each
// node's peer API, the local node included.
package network

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// peerBaseURL is the URL prefix of peer requests. The host is a label: the
// client dials the chosen node through its own transport.
const peerBaseURL = "http://peer"

// maxErrorBody bounds the error body read from a peer.
const maxErrorBody = 64 << 10

// Adapter implements provider.GoAdapter for network providers.
type Adapter struct {
	service *network.Service
}

// New builds the adapter over the network service.
func New(service *network.Service) *Adapter {
	return &Adapter{service: service}
}

// TypeKey names the network provider type.
func (a *Adapter) TypeKey() string { return provider.TypeNetwork }

// ValidateCredentials refuses credentials: network providers hold none.
func (a *Adapter) ValidateCredentials(map[string]any) error {
	return fmt.Errorf("network providers hold no credentials: %w", apierrors.ErrInvalidInput)
}

// NeedsRefresh reports that network providers refresh nothing.
func (a *Adapter) NeedsRefresh(*models.Credential) bool { return false }

// RefreshCredential refuses: network providers hold no credentials.
func (a *Adapter) RefreshCredential(context.Context, *models.Credential) (map[string]any, error) {
	return nil, provider.ErrNotRefreshable
}

// GetModelInfos returns the merged catalog of the network.
func (a *Adapter) GetModelInfos(_ context.Context, _ *models.Credential, providerConfig map[string]any) ([]models.ModelInfo, error) {
	networkID, ok := providerConfig[provider.NetworkIDSettingKey].(string)
	if !ok || networkID == "" {
		return nil, errors.New("network provider configuration carries no network id")
	}
	return a.service.Models(networkID)
}

// target is the parsed model of a network request.
type target struct {
	providerID string
	catalogKey string
	modelName  string
}

// parseModel splits network:<slug>/<catalog key>/<model>.
func parseModel(model models.ModelId) (target, error) {
	providerID, rest, err := model.Parse()
	if err != nil {
		return target{}, err
	}
	catalogKey, modelName, ok := strings.Cut(rest, "/")
	if !ok || catalogKey == "" || modelName == "" {
		return target{}, &models.ProviderError{StatusCode: http.StatusBadRequest, Code: apierrors.CodeInvalidRequest, Message: fmt.Sprintf("network model %q must read <network>/<provider>/<model>", model)}
	}
	return target{providerID: providerID, catalogKey: catalogKey, modelName: modelName}, nil
}

// remoteModel is the model id on the executing node.
func remoteModel(chosen network.Target, modelName string) models.ModelId {
	return models.ModelId(chosen.ProviderID + "/" + modelName)
}

// send runs one HTTP request on a target. A transport failure is a path
// failure: the next offer runs.
func send(ctx context.Context, chosen network.Target, method, path, contentType string, body []byte) (*http.Response, network.Next, error) {
	request, err := http.NewRequestWithContext(ctx, method, peerBaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, network.Next{}, fmt.Errorf("build peer request: %w", err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request.Header.Set(network.ShareHeader, chosen.ShareID)
	response, err := chosen.Client().Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, network.Next{}, ctx.Err()
		}
		return nil, network.Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: fmt.Sprintf("The node cannot be reached: %v", err)}
	}
	if response.StatusCode >= http.StatusBadRequest {
		defer response.Body.Close()
		next, failure := classify(response)
		return nil, next, failure
	}
	return response, network.Next{}, nil
}

// classify turns a peer error response into a provider error and decides
// whether another node may answer differently.
func classify(response *http.Response) (network.Next, error) {
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBody))
	if err != nil {
		return network.Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node response ends early."}
	}
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	code := ""
	message := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error.Message != "" {
		message = envelope.Error.Message
		if text, ok := envelope.Error.Code.(string); ok {
			code = text
		}
		if code == "" {
			code = envelope.Error.Type
		}
	}
	failure := &models.ProviderError{StatusCode: response.StatusCode, Code: code, Message: message}
	if failure.Message == "" {
		failure.Message = http.StatusText(response.StatusCode)
	}
	retryAfter := time.Duration(0)
	if seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After"))); err == nil && seconds > 0 {
		retryAfter = time.Duration(seconds) * time.Second
	}
	switch code {
	case apierrors.CodeRateLimit, apierrors.CodeQuotaExceeded, apierrors.CodePaymentRequired, apierrors.CodeNetworkBusy, "rate_limit_exceeded", "insufficient_quota":
		return network.Next{Continue: true, Mute: max(retryAfter, time.Second)}, failure
	case apierrors.CodeModelNotFound, apierrors.CodeProviderNotAllowed, apierrors.CodeModelNotAllowed, apierrors.CodeCredentialNotAllow,
		apierrors.CodeProviderNotFound, apierrors.CodeProviderDisabled, apierrors.CodeEndpointUnsupported, apierrors.CodeNoCredential, "network_not_member":
		return network.Next{Continue: true, Stale: true}, failure
	}
	switch {
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusPaymentRequired:
		return network.Next{Continue: true, Mute: max(retryAfter, time.Second)}, failure
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound:
		return network.Next{Continue: true, Stale: true}, failure
	case response.StatusCode < http.StatusInternalServerError:
		return network.Next{}, failure
	default:
		return network.Next{Continue: true}, failure
	}
}

// postJSON sends one JSON request and decodes a JSON answer.
func postJSON[Response any](ctx context.Context, chosen network.Target, path string, payload any) (*Response, network.Next, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, network.Next{}, fmt.Errorf("encode peer request: %w", err)
	}
	response, next, err := send(ctx, chosen, http.MethodPost, path, "application/json", body)
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	var output Response
	if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
		return nil, network.Next{Continue: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: fmt.Sprintf("The node answer does not decode: %v", err)}
	}
	return &output, network.Next{}, nil
}

// run dispatches one request of a network model and returns its result.
func run[Response any](ctx context.Context, a *Adapter, model models.ModelId, attempt func(ctx context.Context, chosen network.Target, modelName string) (*Response, network.Next, error)) (*Response, error) {
	parsed, err := parseModel(model)
	if err != nil {
		return nil, err
	}
	var result *Response
	err = a.service.Dispatch(ctx, parsed.providerID, parsed.catalogKey, parsed.modelName, func(ctx context.Context, chosen network.Target) (network.Next, error) {
		output, next, err := attempt(ctx, chosen, parsed.modelName)
		if err != nil {
			return next, err
		}
		result = output
		return network.Next{}, nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Complete runs a chat completion.
func (a *Adapter) Complete(ctx context.Context, _ []*models.Credential, request *models.ChatCompletionRequest, _ map[string]any) (*models.ChatCompletionResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.ChatCompletionResponse, network.Next, error) {
		forwarded := *request
		forwarded.Model = remoteModel(chosen, modelName)
		forwarded.Stream = false
		return postJSON[models.ChatCompletionResponse](ctx, chosen, "/v1/chat/completions", &forwarded)
	})
}

// CompleteStream runs a streaming chat completion. Another node takes over
// only before the first byte reaches the client.
func (a *Adapter) CompleteStream(ctx context.Context, _ []*models.Credential, request *models.ChatCompletionRequest, writer io.Writer, _ map[string]any) error {
	gate := httpkit.NewFirstByteGate(writer)
	_, err := run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*struct{}, network.Next, error) {
		forwarded := *request
		forwarded.Model = remoteModel(chosen, modelName)
		forwarded.Stream = true
		body, err := json.Marshal(&forwarded)
		if err != nil {
			return nil, network.Next{}, fmt.Errorf("encode peer request: %w", err)
		}
		response, next, err := send(ctx, chosen, http.MethodPost, "/v1/chat/completions", "application/json", body)
		if err != nil {
			return nil, next, err
		}
		defer response.Body.Close()
		if _, err := io.Copy(gate, response.Body); err != nil {
			failure := &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: fmt.Sprintf("The node stream ends early: %v", err)}
			return nil, network.Next{Continue: !gate.Written(), Path: true}, failure
		}
		return &struct{}{}, network.Next{}, nil
	})
	return err
}

// Embed runs an embeddings request.
func (a *Adapter) Embed(ctx context.Context, _ []*models.Credential, request *models.EmbeddingsRequest, _ map[string]any) (*models.EmbeddingsResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.EmbeddingsResponse, network.Next, error) {
		forwarded := *request
		forwarded.Model = remoteModel(chosen, modelName)
		forwarded.EncodingFormat = "float"
		return postJSON[models.EmbeddingsResponse](ctx, chosen, "/v1/embeddings", &forwarded)
	})
}

// Moderate runs a moderation request.
func (a *Adapter) Moderate(ctx context.Context, _ []*models.Credential, request *models.ModerationRequest, _ map[string]any) (*models.ModerationResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.ModerationResponse, network.Next, error) {
		payload := map[string]any{"model": remoteModel(chosen, modelName), "input": request.Input}
		return postJSON[models.ModerationResponse](ctx, chosen, "/v1/moderations", payload)
	})
}

// GenerateImage runs an image generation, edit or variation. Edits and
// variations travel as the multipart uploads the peer edge parses.
func (a *Adapter) GenerateImage(ctx context.Context, _ []*models.Credential, request *models.ImageGenerationRequest, _ map[string]any) (*models.ImageGenerationResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.ImageGenerationResponse, network.Next, error) {
		if request.ImageB64 == "" {
			forwarded := *request
			forwarded.Model = remoteModel(chosen, modelName)
			return postJSON[models.ImageGenerationResponse](ctx, chosen, "/v1/images/generations", &forwarded)
		}
		path := "/v1/images/edits"
		if strings.TrimSpace(request.Prompt) == "" {
			path = "/v1/images/variations"
		}
		fields := map[string]string{"model": string(remoteModel(chosen, modelName)), "prompt": request.Prompt, "size": request.Size, "response_format": request.ResponseFormat}
		if request.N > 0 {
			fields["n"] = strconv.Itoa(request.N)
		}
		image, err := base64.StdEncoding.DecodeString(request.ImageB64)
		if err != nil {
			return nil, network.Next{}, &models.ProviderError{StatusCode: http.StatusBadRequest, Code: apierrors.CodeInvalidRequest, Message: "image_b64 is not valid base64"}
		}
		files := []multipartFile{{field: "image", name: fileName(request.ImageName, "image.png"), contentType: "application/octet-stream", data: image}}
		if request.MaskB64 != "" {
			mask, err := base64.StdEncoding.DecodeString(request.MaskB64)
			if err != nil {
				return nil, network.Next{}, &models.ProviderError{StatusCode: http.StatusBadRequest, Code: apierrors.CodeInvalidRequest, Message: "mask_b64 is not valid base64"}
			}
			files = append(files, multipartFile{field: "mask", name: "mask.png", contentType: "application/octet-stream", data: mask})
		}
		return postMultipart[models.ImageGenerationResponse](ctx, chosen, path, fields, nil, files)
	})
}

// Transcribe runs a transcription or translation. The peer answers in the
// verbose JSON shape; the origin renders the client's format.
func (a *Adapter) Transcribe(ctx context.Context, _ []*models.Credential, request *models.TranscriptionRequest, _ map[string]any) (*models.TranscriptionResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.TranscriptionResponse, network.Next, error) {
		path := "/v1/audio/transcriptions"
		if request.Task == "translate" {
			path = "/v1/audio/translations"
		}
		fields := map[string]string{"model": string(remoteModel(chosen, modelName)), "language": request.Language, "prompt": request.Prompt, "response_format": "verbose_json"}
		if request.Temperature != nil {
			fields["temperature"] = strconv.FormatFloat(*request.Temperature, 'f', -1, 64)
		}
		repeated := map[string][]string{"timestamp_granularities[]": request.TimestampGranularities}
		files := []multipartFile{{field: "file", name: fileName(request.FileName, "audio"), contentType: request.ContentType, data: request.File}}
		return postMultipart[models.TranscriptionResponse](ctx, chosen, path, fields, repeated, files)
	})
}

// Speech runs a text-to-speech request.
func (a *Adapter) Speech(ctx context.Context, _ []*models.Credential, request *models.SpeechRequest, _ map[string]any) (*models.SpeechResponse, error) {
	return run(ctx, a, request.Model, func(ctx context.Context, chosen network.Target, modelName string) (*models.SpeechResponse, network.Next, error) {
		forwarded := *request
		forwarded.Model = remoteModel(chosen, modelName)
		body, err := json.Marshal(&forwarded)
		if err != nil {
			return nil, network.Next{}, fmt.Errorf("encode peer request: %w", err)
		}
		response, next, err := send(ctx, chosen, http.MethodPost, "/v1/audio/speech", "application/json", body)
		if err != nil {
			return nil, next, err
		}
		defer response.Body.Close()
		audio, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, network.Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node audio ends early."}
		}
		format := request.ResponseFormat
		if format == "" {
			format = "mp3"
		}
		return &models.SpeechResponse{Audio: audio, Format: format}, network.Next{}, nil
	})
}

// videoJob encodes a job the network provider submitted: the node, the
// share and the job id on that node, so polls reach the same node.
type videoJob struct {
	nodeID  string
	shareID string
	jobID   string
}

func (job videoJob) encode() string {
	return job.nodeID + "~" + job.shareID + "~" + job.jobID
}

func decodeVideoJob(text string) (videoJob, bool) {
	parts := strings.SplitN(text, "~", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return videoJob{}, false
	}
	return videoJob{nodeID: parts[0], shareID: parts[1], jobID: parts[2]}, true
}

// SubmitVideo submits a video job. A continuation of an earlier network job
// runs on the node that holds it.
func (a *Adapter) SubmitVideo(ctx context.Context, _ []*models.Credential, request *models.VideoGenerationRequest, _ map[string]any) (*models.VideoGenerationResponse, error) {
	parsed, err := parseModel(request.Model)
	if err != nil {
		return nil, err
	}
	var result *models.VideoGenerationResponse
	attempt := func(ctx context.Context, chosen network.Target) (network.Next, error) {
		forwarded := *request
		forwarded.Model = remoteModel(chosen, parsed.modelName)
		if previous, ok := decodeVideoJob(request.PreviousJobID); ok {
			forwarded.PreviousJobID = previous.jobID
		}
		output, next, err := postJSON[models.VideoGenerationResponse](ctx, chosen, "/v1/videos", &forwarded)
		if err != nil {
			return next, err
		}
		output.ID = videoJob{nodeID: chosen.NodeID, shareID: chosen.ShareID, jobID: output.ID}.encode()
		result = output
		return network.Next{}, nil
	}
	if previous, ok := decodeVideoJob(request.PreviousJobID); ok {
		err = a.service.DispatchTo(ctx, parsed.providerID, previous.nodeID, previous.shareID, attempt)
	} else {
		err = a.service.Dispatch(ctx, parsed.providerID, parsed.catalogKey, parsed.modelName, attempt)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// PollVideo polls a job on the node that holds it.
func (a *Adapter) PollVideo(ctx context.Context, _ []*models.Credential, model models.ModelId, upstreamJobID string, _ map[string]any) (*models.VideoGenerationResponse, error) {
	parsed, err := parseModel(model)
	if err != nil {
		return nil, err
	}
	job, ok := decodeVideoJob(upstreamJobID)
	if !ok {
		return nil, &models.ProviderError{StatusCode: http.StatusNotFound, Code: apierrors.CodeNotFound, Message: "The video job id is not a network job."}
	}
	var result *models.VideoGenerationResponse
	err = a.service.DispatchTo(ctx, parsed.providerID, job.nodeID, job.shareID, func(ctx context.Context, chosen network.Target) (network.Next, error) {
		response, next, err := send(ctx, chosen, http.MethodGet, "/v1/videos/"+job.jobID, "", nil)
		if err != nil {
			return next, err
		}
		defer response.Body.Close()
		var output models.VideoGenerationResponse
		if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
			return network.Next{}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: "The node answer does not decode."}
		}
		output.ID = upstreamJobID
		result = &output
		return network.Next{}, nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// VideoContent downloads a job asset from the node that holds it.
func (a *Adapter) VideoContent(ctx context.Context, _ []*models.Credential, model models.ModelId, upstreamJobID string, index int, _ map[string]any) (*models.VideoContentResponse, error) {
	parsed, err := parseModel(model)
	if err != nil {
		return nil, err
	}
	job, ok := decodeVideoJob(upstreamJobID)
	if !ok {
		return nil, &models.ProviderError{StatusCode: http.StatusNotFound, Code: apierrors.CodeNotFound, Message: "The video job id is not a network job."}
	}
	var result *models.VideoContentResponse
	err = a.service.DispatchTo(ctx, parsed.providerID, job.nodeID, job.shareID, func(ctx context.Context, chosen network.Target) (network.Next, error) {
		path := fmt.Sprintf("/v1/videos/%s/content?index=%d", job.jobID, index)
		response, next, err := send(ctx, chosen, http.MethodGet, path, "", nil)
		if err != nil {
			return next, err
		}
		defer response.Body.Close()
		video, err := io.ReadAll(response.Body)
		if err != nil {
			return network.Next{}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node video ends early."}
		}
		result = &models.VideoContentResponse{Video: video, ContentType: response.Header.Get("Content-Type")}
		return network.Next{}, nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type multipartFile struct {
	field       string
	name        string
	contentType string
	data        []byte
}

func fileName(name, fallback string) string {
	if strings.TrimSpace(name) == "" {
		return fallback
	}
	return name
}

// postMultipart sends a multipart upload and decodes a JSON answer.
func postMultipart[Response any](ctx context.Context, chosen network.Target, path string, fields map[string]string, repeated map[string][]string, files []multipartFile) (*Response, network.Next, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range fields {
		if value == "" {
			continue
		}
		if err := writer.WriteField(name, value); err != nil {
			return nil, network.Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
	}
	for name, values := range repeated {
		for _, value := range values {
			if err := writer.WriteField(name, value); err != nil {
				return nil, network.Next{}, fmt.Errorf("encode peer upload: %w", err)
			}
		}
	}
	for _, file := range files {
		header := make(map[string][]string)
		header["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name=%q; filename=%q`, file.field, file.name)}
		header["Content-Type"] = []string{file.contentType}
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, network.Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
		if _, err := part.Write(file.data); err != nil {
			return nil, network.Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, network.Next{}, fmt.Errorf("encode peer upload: %w", err)
	}
	response, next, err := send(ctx, chosen, http.MethodPost, path, writer.FormDataContentType(), body.Bytes())
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	var output Response
	if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
		return nil, network.Next{Continue: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: fmt.Sprintf("The node answer does not decode: %v", err)}
	}
	return &output, network.Next{}, nil
}
