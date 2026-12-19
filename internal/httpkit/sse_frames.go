package httpkit

import (
	"bytes"
	"fmt"
)

// MaxSSEFrame bounds the bytes a stream reader buffers for one SSE frame or
// line, so an upstream that never ends one cannot grow memory without limit.
const MaxSSEFrame = 4 << 20

// SSEFrameSplitter splits a Server-Sent Events byte stream into frames. A
// line ends at "\n" with an optional "\r" before it, and a frame ends at an
// empty line. Splitting on lines instead of on "\n\n" keeps CRLF streams
// and streams whose line endings were rewritten in part working.
type SSEFrameSplitter struct {
	partial []byte
	frame   []byte
	err     error
}

// Feed consumes p and calls handle with every completed frame: its lines
// without line endings, joined by "\n". The frame bytes are valid only during
// the call. A frame over MaxSSEFrame fails this and every later call, because
// the frames after a dropped one would translate into a corrupt stream.
func (s *SSEFrameSplitter) Feed(p []byte, handle func(frame []byte) error) error {
	if s.err != nil {
		return s.err
	}
	for len(p) > 0 {
		newline := bytes.IndexByte(p, '\n')
		if newline < 0 {
			if len(s.frame)+len(s.partial)+len(p) > MaxSSEFrame {
				return s.failOversized()
			}
			s.partial = append(s.partial, p...)
			break
		}
		line := p[:newline]
		p = p[newline+1:]
		if len(s.frame)+len(s.partial)+len(line) > MaxSSEFrame {
			return s.failOversized()
		}
		if len(s.partial) > 0 {
			s.partial = append(s.partial, line...)
			line = s.partial
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > 0 {
			if len(s.frame) > 0 {
				s.frame = append(s.frame, '\n')
			}
			s.frame = append(s.frame, line...)
		}
		s.partial = s.partial[:0]
		if err := s.checkSize(); err != nil {
			return err
		}
		if len(line) == 0 && len(s.frame) > 0 {
			frame := s.frame
			s.frame = s.frame[:0]
			if err := handle(frame); err != nil {
				return err
			}
		}
	}
	return s.checkSize()
}

// End calls handle with a frame the stream left without its closing empty
// line, if any.
func (s *SSEFrameSplitter) End(handle func(frame []byte) error) error {
	if s.err != nil {
		return s.err
	}
	if line := bytes.TrimSuffix(s.partial, []byte{'\r'}); len(line) > 0 {
		if len(s.frame) > 0 {
			s.frame = append(s.frame, '\n')
		}
		s.frame = append(s.frame, line...)
	}
	s.partial = s.partial[:0]
	if len(s.frame) == 0 {
		return nil
	}
	frame := s.frame
	s.frame = s.frame[:0]
	return handle(frame)
}

func (s *SSEFrameSplitter) checkSize() error {
	if len(s.frame)+len(s.partial) <= MaxSSEFrame {
		return nil
	}
	return s.failOversized()
}

func (s *SSEFrameSplitter) failOversized() error {
	s.partial = nil
	s.frame = nil
	s.err = fmt.Errorf("sse frame exceeds %d bytes", MaxSSEFrame)
	return s.err
}
