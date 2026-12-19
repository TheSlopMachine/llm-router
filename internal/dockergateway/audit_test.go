package dockergateway

import (
	"bufio"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCopyChunkedRejectsOversizedLines(t *testing.T) {
	oversizedSize := strings.Repeat("a", maxHeaderBytes+16) + "\r\n"
	var out bytes.Buffer
	err := copyChunked(&out, bufio.NewReader(strings.NewReader(oversizedSize)))
	if !errors.Is(err, errHeaderTooLarge) {
		t.Fatalf("expected errHeaderTooLarge for oversized chunk size line, got %v", err)
	}

	oversizedTrailer := "0\r\nX-Big: " + strings.Repeat("b", maxHeaderBytes+16) + "\r\n\r\n"
	out.Reset()
	err = copyChunked(&out, bufio.NewReader(strings.NewReader(oversizedTrailer)))
	if !errors.Is(err, errHeaderTooLarge) {
		t.Fatalf("expected errHeaderTooLarge for oversized trailer line, got %v", err)
	}

	badCRLF := "1\r\nx" + strings.Repeat("z", 16) + "\r\n0\r\n\r\n"
	out.Reset()
	err = copyChunked(&out, bufio.NewReader(strings.NewReader(badCRLF)))
	if !errors.Is(err, errMalformedChunked) {
		t.Fatalf("expected errMalformedChunked for oversized chunk CRLF, got %v", err)
	}
}
