// Package httpkit holds shared HTTP transport helpers for the API surfaces.
package httpkit

import "net/http"

// WriteSSEHeaders sets the Server-Sent Events headers shared by every
// streaming endpoint. Callers still own WriteHeader and Flush.
func WriteSSEHeaders(w http.ResponseWriter) {
	writeStreamHeaders(w, "text/event-stream")
}

func writeStreamHeaders(w http.ResponseWriter, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

// StreamWriter is the single owner of streaming response commitment. The
// 200 status and stream headers go out with the first byte, not before routing:
// a failure before any output (unknown provider, no credential, rate limit)
// still answers with its real HTTP status and headers such as Retry-After.
// Every write flushes, so each event reaches the client immediately instead
// of waiting in the server's output buffer.
type StreamWriter struct {
	response    http.ResponseWriter
	flusher     http.Flusher
	contentType string
	started     bool
}

// NewStreamWriter wraps w for SSE streaming. ok is false when w cannot
// flush: the caller then answers with a plain error instead of streaming.
func NewStreamWriter(w http.ResponseWriter) (stream *StreamWriter, ok bool) {
	return newStreamWriter(w, "text/event-stream")
}

// NewJSONStreamWriter wraps w for streamed JSON responses (such as Gemini
// JSON-array streaming without alt=sse).
func NewJSONStreamWriter(w http.ResponseWriter) (stream *StreamWriter, ok bool) {
	return newStreamWriter(w, "application/json")
}

func newStreamWriter(w http.ResponseWriter, contentType string) (*StreamWriter, bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	return &StreamWriter{response: w, flusher: flusher, contentType: contentType}, true
}

// Write commits the stream on first use, writes p and flushes.
func (s *StreamWriter) Write(p []byte) (int, error) {
	s.commit()
	written, err := s.response.Write(p)
	if err == nil {
		s.flusher.Flush()
	}
	return written, err
}

// Flush flushes committed output. Before the first byte it does nothing,
// so an early flush never commits a 200.
func (s *StreamWriter) Flush() {
	if s.started {
		s.flusher.Flush()
	}
}

// Started reports whether the stream committed (status 200 sent). Once true,
// failures must be reported inside the stream.
func (s *StreamWriter) Started() bool { return s.started }

func (s *StreamWriter) commit() {
	if s.started {
		return
	}
	s.started = true
	contentType := s.contentType
	if contentType == "" {
		contentType = "text/event-stream"
	}
	writeStreamHeaders(s.response, contentType)
	s.response.WriteHeader(http.StatusOK)
}
