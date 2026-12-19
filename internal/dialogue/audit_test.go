package dialogue

import (
	"io"
	"strings"
	"testing"
)

func TestStreamAccumulatorCompactsPendingBuffer(t *testing.T) {
	accumulator := NewStreamAccumulator(io.Discard)
	chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n"
	// Alternate partial and finishing writes so len(pending) stays non-zero
	// across iterations and the slice advances forward repeatedly.
	half := len(chunk) / 2
	for i := 0; i < 500; i++ {
		if _, err := accumulator.Write([]byte(chunk[:half])); err != nil {
			t.Fatalf("write first half: %v", err)
		}
		if _, err := accumulator.Write([]byte(chunk[half:] + chunk[:half])); err != nil {
			t.Fatalf("write split chunk: %v", err)
		}
		if _, err := accumulator.Write([]byte(chunk[half:])); err != nil {
			t.Fatalf("write remainder: %v", err)
		}
	}
	if cap(accumulator.pending) > 4096 {
		t.Fatalf("pending backing array grew to %d bytes, want <= 4096", cap(accumulator.pending))
	}
	message, ok := accumulator.Message()
	if !ok || len(message.Content) != 1000 || !strings.HasPrefix(message.Content, "xxx") {
		t.Fatalf("reconstructed message mismatch: ok=%v len=%d", ok, len(message.Content))
	}
}
