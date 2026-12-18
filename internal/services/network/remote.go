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

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// Peer requests use the OpenAI shape: it is the contract that stays stable
// between router versions, internal Go structs are not. The model id needs
// no rewrite because every router serves a pooled model under the same id.

// peerBaseURL is the URL prefix of peer requests. The host is a label: the
// client dials the chosen node through its own transport.
const peerBaseURL = "http://peer"

// maxErrorBody bounds the error body read from a peer.
const maxErrorBody = 64 << 10

// Classify decides what the pool does after the local leg failed, with the
// same rules a peer answer gets.
func Classify(err error) Next {
	mapped := apierrors.ToAPIError(err)
	retryAfter := time.Duration(0)
	var providerError *models.ProviderError
	if errors.As(err, &providerError) {
		retryAfter = parseRetryAfter(providerError.Headers["Retry-After"])
	}
	return classifyFailure(mapped.Status, mapped.Code, retryAfter)
}

// classifyFailure decides whether another candidate may answer differently.
func classifyFailure(status int, code string, retryAfter time.Duration) Next {
	switch code {
	case apierrors.CodeRateLimit, apierrors.CodeQuotaExceeded, apierrors.CodePaymentRequired, apierrors.CodeNetworkBusy, "rate_limit_exceeded", "insufficient_quota":
		return Next{Continue: true, Mute: max(retryAfter, time.Second)}
	case apierrors.CodeModelNotFound, apierrors.CodeProviderNotAllowed, apierrors.CodeModelNotAllowed, apierrors.CodeCredentialNotAllow,
		apierrors.CodeProviderNotFound, apierrors.CodeProviderDisabled, apierrors.CodeEndpointUnsupported, apierrors.CodeNoCredential, "network_not_member":
		return Next{Continue: true, Stale: true}
	}
	switch {
	case status == http.StatusTooManyRequests || status == http.StatusPaymentRequired:
		return Next{Continue: true, Mute: max(retryAfter, time.Second)}
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound:
		return Next{Continue: true, Stale: true}
	case status < http.StatusInternalServerError:
		return Next{}
	default:
		return Next{Continue: true}
	}
}

func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// send runs one HTTP request on a peer target. A transport failure is a
// path failure: the next candidate runs.
func send(ctx context.Context, target Target, method, path, contentType string, body []byte) (*http.Response, Next, error) {
	request, err := http.NewRequestWithContext(ctx, method, peerBaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, Next{}, fmt.Errorf("build peer request: %w", err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request.Header.Set(ShareHeader, target.ShareID)
	if session := dialogue.SessionFromContext(ctx); session != nil && session.ID() != "" {
		request.Header.Set("X-Session-ID", session.ID())
	}
	response, err := target.Client().Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, Next{}, ctx.Err()
		}
		return nil, Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: fmt.Sprintf("The node cannot be reached: %v", err)}
	}
	if response.StatusCode >= http.StatusBadRequest {
		defer response.Body.Close()
		next, failure := classifyResponse(response)
		return nil, next, failure
	}
	return response, Next{}, nil
}

// classifyResponse turns a peer error response into a provider error with
// its status, code and retry delay intact.
func classifyResponse(response *http.Response) (Next, error) {
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBody))
	if err != nil {
		return Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node response ends early."}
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
	retryAfter := parseRetryAfter(response.Header.Get("Retry-After"))
	if retryAfter > 0 {
		failure.Headers = map[string]string{"Retry-After": strconv.Itoa(int(retryAfter / time.Second))}
	}
	return classifyFailure(response.StatusCode, code, retryAfter), failure
}

// postJSON sends one JSON request and decodes a JSON answer.
func postJSON[Response any](ctx context.Context, target Target, path string, payload any) (*Response, Next, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, Next{}, fmt.Errorf("encode peer request: %w", err)
	}
	response, next, err := send(ctx, target, http.MethodPost, path, "application/json", body)
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	var output Response
	if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
		return nil, Next{Continue: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: fmt.Sprintf("The node answer does not decode: %v", err)}
	}
	return &output, Next{}, nil
}

// RemoteComplete runs a chat completion on a peer.
func RemoteComplete(ctx context.Context, target Target, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, Next, error) {
	forwarded := *request
	forwarded.Stream = false
	return postJSON[models.ChatCompletionResponse](ctx, target, "/v1/chat/completions", &forwarded)
}

// RemoteCompleteStream runs a streaming chat completion on a peer. The pool
// moves on only while the gate has passed no byte to the client.
func RemoteCompleteStream(ctx context.Context, target Target, request *models.ChatCompletionRequest, gate *httpkit.FirstByteGate) (Next, error) {
	forwarded := *request
	forwarded.Stream = true
	body, err := json.Marshal(&forwarded)
	if err != nil {
		return Next{}, fmt.Errorf("encode peer request: %w", err)
	}
	response, next, err := send(ctx, target, http.MethodPost, "/v1/chat/completions", "application/json", body)
	if err != nil {
		return next, err
	}
	defer response.Body.Close()
	if _, err := io.Copy(gate, response.Body); err != nil {
		failure := &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: fmt.Sprintf("The node stream ends early: %v", err)}
		return Next{Continue: !gate.Written(), Path: true}, failure
	}
	return Next{}, nil
}

// RemoteEmbed runs an embeddings request on a peer.
func RemoteEmbed(ctx context.Context, target Target, request *models.EmbeddingsRequest) (*models.EmbeddingsResponse, Next, error) {
	forwarded := *request
	forwarded.EncodingFormat = "float"
	return postJSON[models.EmbeddingsResponse](ctx, target, "/v1/embeddings", &forwarded)
}

// RemoteModerate runs a moderation request on a peer.
func RemoteModerate(ctx context.Context, target Target, request *models.ModerationRequest) (*models.ModerationResponse, Next, error) {
	payload := map[string]any{"model": request.Model, "input": request.Input}
	return postJSON[models.ModerationResponse](ctx, target, "/v1/moderations", payload)
}

// RemoteGenerateImage runs an image generation, edit or variation on a
// peer. Edits and variations travel as the multipart uploads the peer edge
// parses.
func RemoteGenerateImage(ctx context.Context, target Target, request *models.ImageGenerationRequest) (*models.ImageGenerationResponse, Next, error) {
	if request.ImageB64 == "" {
		forwarded := *request
		return postJSON[models.ImageGenerationResponse](ctx, target, "/v1/images/generations", &forwarded)
	}
	path := "/v1/images/edits"
	if strings.TrimSpace(request.Prompt) == "" {
		path = "/v1/images/variations"
	}
	fields := map[string]string{"model": string(request.Model), "prompt": request.Prompt, "size": request.Size, "response_format": request.ResponseFormat}
	if request.N > 0 {
		fields["n"] = strconv.Itoa(request.N)
	}
	image, err := base64.StdEncoding.DecodeString(request.ImageB64)
	if err != nil {
		return nil, Next{}, &models.ProviderError{StatusCode: http.StatusBadRequest, Code: apierrors.CodeInvalidRequest, Message: "image_b64 is not valid base64"}
	}
	files := []multipartFile{{field: "image", name: fileName(request.ImageName, "image.png"), contentType: "application/octet-stream", data: image}}
	if request.MaskB64 != "" {
		mask, err := base64.StdEncoding.DecodeString(request.MaskB64)
		if err != nil {
			return nil, Next{}, &models.ProviderError{StatusCode: http.StatusBadRequest, Code: apierrors.CodeInvalidRequest, Message: "mask_b64 is not valid base64"}
		}
		files = append(files, multipartFile{field: "mask", name: "mask.png", contentType: "application/octet-stream", data: mask})
	}
	return postMultipart[models.ImageGenerationResponse](ctx, target, path, fields, nil, files)
}

// RemoteTranscribe runs a transcription or translation on a peer. The peer
// answers in the verbose JSON shape; the origin renders the client's
// format.
func RemoteTranscribe(ctx context.Context, target Target, request *models.TranscriptionRequest) (*models.TranscriptionResponse, Next, error) {
	path := "/v1/audio/transcriptions"
	if request.Task == "translate" {
		path = "/v1/audio/translations"
	}
	fields := map[string]string{"model": string(request.Model), "language": request.Language, "prompt": request.Prompt, "response_format": "verbose_json"}
	if request.Temperature != nil {
		fields["temperature"] = strconv.FormatFloat(*request.Temperature, 'f', -1, 64)
	}
	repeated := map[string][]string{"timestamp_granularities[]": request.TimestampGranularities}
	files := []multipartFile{{field: "file", name: fileName(request.FileName, "audio"), contentType: request.ContentType, data: request.File}}
	return postMultipart[models.TranscriptionResponse](ctx, target, path, fields, repeated, files)
}

// RemoteSpeech runs a text-to-speech request on a peer.
func RemoteSpeech(ctx context.Context, target Target, request *models.SpeechRequest) (*models.SpeechResponse, Next, error) {
	forwarded := *request
	body, err := json.Marshal(&forwarded)
	if err != nil {
		return nil, Next{}, fmt.Errorf("encode peer request: %w", err)
	}
	response, next, err := send(ctx, target, http.MethodPost, "/v1/audio/speech", "application/json", body)
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	audio, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, Next{Continue: true, Path: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node audio ends early."}
	}
	format := request.ResponseFormat
	if format == "" {
		format = "mp3"
	}
	return &models.SpeechResponse{Audio: audio, Format: format}, Next{}, nil
}

// RemoteSubmitVideo submits a video job on a peer. The answer carries the
// job id on that peer; polls must go to the same offer.
func RemoteSubmitVideo(ctx context.Context, target Target, request *models.VideoGenerationRequest) (*models.VideoGenerationResponse, Next, error) {
	forwarded := *request
	return postJSON[models.VideoGenerationResponse](ctx, target, "/v1/videos", &forwarded)
}

// RemotePollVideo polls a job on the peer that holds it.
func RemotePollVideo(ctx context.Context, target Target, jobID string) (*models.VideoGenerationResponse, Next, error) {
	response, next, err := send(ctx, target, http.MethodGet, "/v1/videos/"+jobID, "", nil)
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	var output models.VideoGenerationResponse
	if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
		return nil, Next{}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: "The node answer does not decode."}
	}
	return &output, Next{}, nil
}

// RemoteVideoContent downloads a job asset from the peer that holds it.
func RemoteVideoContent(ctx context.Context, target Target, jobID string, index int) (*models.VideoContentResponse, Next, error) {
	path := fmt.Sprintf("/v1/videos/%s/content?index=%d", jobID, index)
	response, next, err := send(ctx, target, http.MethodGet, path, "", nil)
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	video, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, Next{}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeTransportError, Message: "The node video ends early."}
	}
	return &models.VideoContentResponse{Video: video, ContentType: response.Header.Get("Content-Type")}, Next{}, nil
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
func postMultipart[Response any](ctx context.Context, target Target, path string, fields map[string]string, repeated map[string][]string, files []multipartFile) (*Response, Next, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range fields {
		if value == "" {
			continue
		}
		if err := writer.WriteField(name, value); err != nil {
			return nil, Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
	}
	for name, values := range repeated {
		for _, value := range values {
			if err := writer.WriteField(name, value); err != nil {
				return nil, Next{}, fmt.Errorf("encode peer upload: %w", err)
			}
		}
	}
	for _, file := range files {
		header := make(map[string][]string)
		header["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name=%q; filename=%q`, file.field, file.name)}
		header["Content-Type"] = []string{file.contentType}
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
		if _, err := part.Write(file.data); err != nil {
			return nil, Next{}, fmt.Errorf("encode peer upload: %w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, Next{}, fmt.Errorf("encode peer upload: %w", err)
	}
	response, next, err := send(ctx, target, http.MethodPost, path, writer.FormDataContentType(), body.Bytes())
	if err != nil {
		return nil, next, err
	}
	defer response.Body.Close()
	var output Response
	if err := json.NewDecoder(response.Body).Decode(&output); err != nil {
		return nil, Next{Continue: true}, &models.ProviderError{StatusCode: http.StatusBadGateway, Code: apierrors.CodeUpstreamError, Message: fmt.Sprintf("The node answer does not decode: %v", err)}
	}
	return &output, Next{}, nil
}
