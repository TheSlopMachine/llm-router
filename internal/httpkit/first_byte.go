package httpkit

import "io"

// FirstByteGate tracks whether the first byte of a stream reached the
// client. Backends that fail over between members or nodes stop failing
// over once it has: the stream then belongs to the one that wrote it.
type FirstByteGate struct {
	writer  io.Writer
	written bool
}

// NewFirstByteGate wraps a writer.
func NewFirstByteGate(writer io.Writer) *FirstByteGate {
	return &FirstByteGate{writer: writer}
}

// Write passes bytes on and records that output started.
func (gate *FirstByteGate) Write(payload []byte) (int, error) {
	written, err := gate.writer.Write(payload)
	if written > 0 {
		gate.written = true
	}
	return written, err
}

// Written reports whether any byte reached the client.
func (gate *FirstByteGate) Written() bool { return gate.written }
