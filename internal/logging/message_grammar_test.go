package logging

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// logMessage captures the first string literal of a log call.
var logMessage = regexp.MustCompile(`(?:\.(?:Debug|Info|Warn|Error)|\blog(?:Debug|Info|Warn|Error)|\bdebugFailure|\blogFailure|\bfailService)\((?:[^"\n]*,\s*)?"([A-Z][^"]*)"`)

// lowercaseMessage captures a message that starts with a lowercase letter.
// It reads logger calls only: the message is the first string argument, so a
// field name or an HTTP response text never matches.
var lowercaseMessage = regexp.MustCompile(`(?:[Ll]ogger(?:\(\))?\.(?:Debug|Info|Warn|Error)\(|\blog(?:Debug|Info|Warn|Error)\(|\.Log\([^"\n,]+,[^"\n,]+,)\s*"([a-z][^"]*)"`)

// pastFailure matches the retired failure forms: "X failed" and "Failed to X".
var pastFailure = regexp.MustCompile(`(?:^Failed to |\bfailed\b)`)

// TestLogMessagesUsePresentFailureForm keeps failures in one form, `X fails`,
// and every message starting with a capital letter, so one filter family
// covers them (docs/BACKEND.md, Logging).
func TestLogMessagesUsePresentFailureForm(t *testing.T) {
	scanned := 0
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, walkError error) error {
		if walkError != nil {
			return walkError
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, readError := os.ReadFile(path)
		if readError != nil {
			return readError
		}
		for _, match := range logMessage.FindAllStringSubmatch(string(source), -1) {
			scanned++
			if pastFailure.MatchString(match[1]) {
				t.Errorf("%s: log message %q uses the past form: write `X fails`", path, match[1])
			}
		}
		for _, match := range lowercaseMessage.FindAllStringSubmatch(string(source), -1) {
			t.Errorf("%s: log message %q starts with a lowercase letter", path, match[1])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 500 {
		t.Fatalf("scanned %d log messages: the pattern no longer finds the log calls", scanned)
	}
}
