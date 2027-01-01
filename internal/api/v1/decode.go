package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

type uploadLimitKey struct{}

// withMaxUploadBytes stores the active per-upload limit in ctx.
func withMaxUploadBytes(ctx context.Context, limit int64) context.Context {
	if limit <= 0 {
		return ctx
	}
	return context.WithValue(ctx, uploadLimitKey{}, limit)
}

func maxUploadBytesFromContext(ctx context.Context) int64 {
	if ctx != nil {
		if limit, ok := ctx.Value(uploadLimitKey{}).(int64); ok && limit > 0 {
			return limit
		}
	}
	return models.DefaultMaxUploadBytes
}

// maxJSONBodyBytes is the default JSON body cap used by tests and fallback paths.
var maxJSONBodyBytes = models.MaxJSONBodyBytes(models.DefaultMaxUploadBytes)

// errBodyTooLarge reports a JSON body over the active body size limit.
var errBodyTooLarge = errors.New("request body too large")

// decodeJSONBody parses a JSON request body under the active upload size limit.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, target any) error {
	limit := models.MaxJSONBodyBytes(maxUploadBytesFromContext(r.Context()))
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(target); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errBodyTooLarge
		}
		return err
	}
	return nil
}

// isBodyTooLarge reports an over-limit JSON body for negotiated envelopes.
func isBodyTooLarge(err error) bool {
	return errors.Is(err, errBodyTooLarge)
}

// writeDecodeError maps body decode failures in the OpenAI envelope.
// OpenAI-only callers have no negotiated shape, so delegate to the
// negotiated variant with a headerless request: empty headers force the
// OpenAI branch, keeping status codes and envelope identical. The real
// request still drives the log keys.
func (h *Handler) writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	h.logDecodeFailure(r, err)
	h.writeCompatDecodeErrorWithoutLog(w, &http.Request{}, err)
}
