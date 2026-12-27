package main

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

func TestGenerateFixtures(t *testing.T) {
	fixtures, err := generateFixtures()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fixtures.Canary, "CANARY-") {
		t.Fatalf("unexpected canary %q", fixtures.Canary)
	}
	if !strings.Contains(string(fixtures.Files["/work/large_input.txt"]), fixtures.Canary) {
		t.Fatalf("large_input.txt missing canary")
	}
	if fixtures.ExpectedSum != 110 || fixtures.ExpectedItems != 4 {
		t.Fatalf("unexpected expected math: sum=%d items=%d", fixtures.ExpectedSum, fixtures.ExpectedItems)
	}
	imageData, err := png.Decode(bytes.NewReader(fixtures.Files["/work/blind.png"]))
	if err != nil {
		t.Fatalf("blind.png decode failed: %v", err)
	}
	if imageData.Bounds().Dx() != 256 || imageData.Bounds().Dy() != 256 {
		t.Fatalf("unexpected blind.png bounds: %v", imageData.Bounds())
	}
	if fixtures.BlindAnswer != fixtures.BlindColor+" "+fixtures.BlindShape {
		t.Fatalf("unexpected blind answer %q", fixtures.BlindAnswer)
	}
}
