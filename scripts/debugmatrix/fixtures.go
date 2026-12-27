package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/big"
	"strings"
)

type cellFixtures struct {
	Files         map[string][]byte
	Canary        string
	ExpectedSum   int
	ExpectedItems int
	BlindColor    string
	BlindShape    string
	BlindAnswer   string
}

func generateFixtures() (cellFixtures, error) {
	canaryBytes := make([]byte, 6)
	if _, err := rand.Read(canaryBytes); err != nil {
		return cellFixtures{}, err
	}
	canary := "CANARY-" + strings.ToUpper(hex.EncodeToString(canaryBytes))

	var large bytes.Buffer
	for line := 1; line <= 260; line++ {
		if line == 241 {
			fmt.Fprintf(&large, "line-%03d: secret_token=%s marker=end-region\n", line, canary)
			continue
		}
		fmt.Fprintf(&large, "line-%03d: payload=abcdefghijklmnopqrstuvwxyz0123456789 segment=alpha-beta-gamma\n", line)
	}

	fixtureText := strings.Join([]string{
		"header: debug-matrix fixture",
		"replace_me: beta",
		`symbols: "$1" '\n' C:\temp\path`,
		"unicode: cafe日本語 λ",
		"",
	}, "\n")

	nestedJSON := "{\n  \"name\": \"matrix-check\",\n  \"items\": [11, 22, 33, 44]\n}\n"

	blindColor, blindShape, blindPNG, err := renderBlindPNG()
	if err != nil {
		return cellFixtures{}, err
	}

	return cellFixtures{
		Files: map[string][]byte{
			"/work/fixture.txt":        []byte(fixtureText),
			"/work/large_input.txt":    large.Bytes(),
			"/work/subdir/nested.json": []byte(nestedJSON),
			"/work/blind.png":          blindPNG,
		},
		Canary:        canary,
		ExpectedSum:   110,
		ExpectedItems: 4,
		BlindColor:    blindColor,
		BlindShape:    blindShape,
		BlindAnswer:   blindColor + " " + blindShape,
	}, nil
}

func randomChoice(options []string) (string, error) {
	index, err := rand.Int(rand.Reader, big.NewInt(int64(len(options))))
	if err != nil {
		return "", err
	}
	return options[index.Int64()], nil
}

func renderBlindPNG() (string, string, []byte, error) {
	colors := map[string]color.RGBA{
		"red":    {R: 220, G: 36, B: 36, A: 255},
		"green":  {R: 32, G: 175, B: 60, A: 255},
		"blue":   {R: 30, G: 85, B: 225, A: 255},
		"yellow": {R: 235, G: 205, B: 25, A: 255},
	}
	colorName, err := randomChoice([]string{"red", "green", "blue", "yellow"})
	if err != nil {
		return "", "", nil, err
	}
	shapeName, err := randomChoice([]string{"circle", "square", "triangle", "cross"})
	if err != nil {
		return "", "", nil, err
	}

	const size = 256
	background := colors[colorName]
	foreground := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	canvas := image.NewRGBA(image.Rect(0, 0, size, size))

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if insideShape(shapeName, float64(x)-128, float64(y)-128) {
				canvas.SetRGBA(x, y, foreground)
			} else {
				canvas.SetRGBA(x, y, background)
			}
		}
	}

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		return "", "", nil, err
	}
	return colorName, shapeName, buffer.Bytes(), nil
}

func insideShape(shape string, dx, dy float64) bool {
	switch shape {
	case "circle":
		return dx*dx+dy*dy <= 72*72
	case "square":
		return math.Abs(dx) <= 64 && math.Abs(dy) <= 64
	case "triangle":
		if dy < -74 || dy > 66 {
			return false
		}
		progress := (dy + 74) / 140
		return math.Abs(dx) <= progress*78
	case "cross":
		vertical := math.Abs(dx) <= 24 && math.Abs(dy) <= 76
		horizontal := math.Abs(dy) <= 24 && math.Abs(dx) <= 76
		return vertical || horizontal
	default:
		return false
	}
}
