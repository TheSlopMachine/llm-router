package dashboard

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
)

func newLoggingHandler(output *bytes.Buffer) *Handler {
	return &Handler{logger: slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug}))}
}

func TestLogFailureLevelFollowsStatus(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusInternalServerError, "level=ERROR"},
		{http.StatusBadGateway, "level=ERROR"},
		{http.StatusConflict, "level=WARN"},
		{http.StatusForbidden, "level=WARN"},
		{http.StatusBadRequest, "level=DEBUG"},
		{http.StatusNotFound, "level=DEBUG"},
	}
	for _, testCase := range cases {
		t.Run(fmt.Sprint(testCase.status), func(t *testing.T) {
			var output bytes.Buffer
			newLoggingHandler(&output).logFailure(testCase.status, "Token update fails")
			if !strings.Contains(output.String(), testCase.want) {
				t.Fatalf("want %s in %q", testCase.want, output.String())
			}
		})
	}
}

func TestFailServiceTreatsDuplicateAsConflict(t *testing.T) {
	var output bytes.Buffer
	recorder := httptest.NewRecorder()
	newLoggingHandler(&output).failService(recorder, http.StatusBadRequest, "Virtual model creation fails", errors.Join(apierrors.ErrAlreadyExists, errors.New("name taken")))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", recorder.Code)
	}
	if !strings.Contains(output.String(), "level=WARN") {
		t.Fatalf("want a warning, got %q", output.String())
	}
}
