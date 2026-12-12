package httpkit

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamWriterDefersCommitUntilFirstByte(t *testing.T) {
	recorder := httptest.NewRecorder()
	stream, ok := NewStreamWriter(recorder)
	if !ok {
		t.Fatal("recorder flushes")
	}
	stream.Flush()
	if stream.Started() || recorder.Flushed {
		t.Fatal("flush before the first byte must not commit")
	}
	// Nothing written yet: the caller can still answer with a real status.
	recorder.WriteHeader(http.StatusTooManyRequests)
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
}

func TestStreamWriterCommitsAndFlushesEveryWrite(t *testing.T) {
	recorder := httptest.NewRecorder()
	stream, _ := NewStreamWriter(recorder)
	if _, err := stream.Write([]byte("data: {}\n\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if !stream.Started() || recorder.Code != http.StatusOK || !recorder.Flushed {
		t.Fatalf("first write must commit 200 and flush, got code=%d flushed=%v", recorder.Code, recorder.Flushed)
	}
	if recorder.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE headers missing: %v", recorder.Header())
	}
}

func TestJSONStreamWriterSetsJSONContentType(t *testing.T) {
	recorder := httptest.NewRecorder()
	stream, ok := NewJSONStreamWriter(recorder)
	if !ok {
		t.Fatal("recorder flushes")
	}
	if _, err := stream.Write([]byte("[{}]")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if recorder.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", recorder.Header().Get("Content-Type"))
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestFirstByteGate(t *testing.T) {
	var buffer bytes.Buffer
	gate := NewFirstByteGate(&buffer)
	if gate.Written() {
		t.Fatal("initial Written() must be false")
	}
	if n, err := gate.Write(nil); err != nil || n != 0 {
		t.Fatalf("empty write: n=%d err=%v", n, err)
	}
	if gate.Written() {
		t.Fatal("0-byte write must keep Written() false")
	}
	if n, err := gate.Write([]byte("hi")); err != nil || n != 2 {
		t.Fatalf("non-empty write: n=%d err=%v", n, err)
	}
	if !gate.Written() || buffer.String() != "hi" {
		t.Fatalf("after write: written=%v buf=%q", gate.Written(), buffer.String())
	}

	failing := NewFirstByteGate(failingWriter{})
	if _, err := failing.Write([]byte("hi")); err == nil {
		t.Fatal("expected write error propagation")
	}
	if failing.Written() {
		t.Fatal("failing 0-byte write must keep Written() false")
	}
}
