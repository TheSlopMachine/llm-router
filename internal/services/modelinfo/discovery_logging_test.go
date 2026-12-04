package modelinfo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

func TestLogProviderFailureLevel(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantLevel string
	}{
		{"disabled plugin is debug", fmt.Errorf("lookup: %w", luaplugin.ErrPluginDisabled), "level=DEBUG"},
		{"other failure warns", errors.New("database is locked"), "level=WARN"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var output bytes.Buffer
			service := &GormService{logger: slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			service.logProviderFailure(context.Background(), "Model cache warm fails", testCase.err, "provider_id", "demo")
			if !strings.Contains(output.String(), testCase.wantLevel) {
				t.Fatalf("want %s in %q", testCase.wantLevel, output.String())
			}
		})
	}
}
