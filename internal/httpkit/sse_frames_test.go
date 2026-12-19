package httpkit

import (
	"bytes"
	"strings"
	"testing"
)

func collectFrames(frames *[]string) func([]byte) error {
	return func(frame []byte) error {
		*frames = append(*frames, string(frame))
		return nil
	}
}

func TestSSEFrameSplitterEndsFramesAtEmptyLines(t *testing.T) {
	stream := "data: a\n\n" +
		"data: b\r\n\r\n" +
		"data: c\n\r\n" +
		"event: x\ndata: d\n\n\n\n" +
		"data: tail"
	var frames []string
	var splitter SSEFrameSplitter
	// One byte per call: every boundary must survive a split write.
	for i := range len(stream) {
		if err := splitter.Feed([]byte{stream[i]}, collectFrames(&frames)); err != nil {
			t.Fatalf("feed: %v", err)
		}
	}
	if err := splitter.End(collectFrames(&frames)); err != nil {
		t.Fatalf("end: %v", err)
	}
	want := []string{"data: a", "data: b", "data: c", "event: x\ndata: d", "data: tail"}
	if strings.Join(frames, "|") != strings.Join(want, "|") {
		t.Fatalf("frames %q, want %q", frames, want)
	}
}

func TestSSEFrameSplitterFailsOverCap(t *testing.T) {
	var frames []string
	var splitter SSEFrameSplitter
	oversized := bytes.Repeat([]byte("x"), MaxSSEFrame+1)
	if err := splitter.Feed(oversized, collectFrames(&frames)); err == nil {
		t.Fatal("a line over the cap must fail")
	}
	if err := splitter.Feed([]byte("data: later\n\n"), collectFrames(&frames)); err == nil {
		t.Fatal("frames after a dropped one must keep failing")
	}
	if err := splitter.End(collectFrames(&frames)); err == nil {
		t.Fatal("end after a dropped frame must fail")
	}
	if len(frames) != 0 {
		t.Fatalf("no frame may reach the handler: %q", frames)
	}

	var lines SSEFrameSplitter
	manyLines := bytes.Repeat([]byte("data: 0123456789\n"), MaxSSEFrame/16)
	if err := lines.Feed(manyLines, collectFrames(&frames)); err == nil {
		t.Fatal("a frame of many lines over the cap must fail")
	}
}

func TestSSEFrameSplitterRejectsOversizedSingleChunkBeforeBuffering(t *testing.T) {
	var frames []string
	var splitter SSEFrameSplitter
	oversized := bytes.Repeat([]byte("x"), MaxSSEFrame+1024)
	if err := splitter.Feed(oversized, collectFrames(&frames)); err == nil {
		t.Fatal("oversized single chunk must fail")
	}
	if cap(splitter.partial) != 0 || cap(splitter.frame) != 0 {
		t.Fatalf("expected buffers cleared, got partial cap=%d frame cap=%d", cap(splitter.partial), cap(splitter.frame))
	}
}
