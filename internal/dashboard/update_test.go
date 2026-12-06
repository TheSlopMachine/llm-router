package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/lifecycle"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
)

// fakeUpdater answers the update routes with fixed values.
type fakeUpdater struct {
	status    lifecycle.UpdateStatus
	statusErr error
	requested time.Time
	startErr  error
}

func (updater *fakeUpdater) Status(context.Context) (lifecycle.UpdateStatus, error) {
	return updater.status, updater.statusErr
}

func (updater *fakeUpdater) Start() (time.Time, error) {
	return updater.requested, updater.startErr
}

func TestUpdateRoutes(t *testing.T) {
	serve := func(updater Updater, method string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		(&Handler{updater: updater}).Register(mux)
		request := httptest.NewRequest(method, "/api/llm-router/dashboard/update", nil)
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	requested := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	updater := &fakeUpdater{
		status:    lifecycle.UpdateStatus{Current: "1.1", Latest: "1.2", Available: true, Blocked: lifecycle.UpdateBlockNeedsRoot},
		requested: requested,
	}

	recorder := serve(updater, http.MethodGet)
	var status map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", recorder.Code, recorder.Body.String())
	}
	if status["current"] != "1.1" || status["latest"] != "1.2" || status["available"] != true || status["blocked"] != "needs_root" || status["pending"] != false {
		t.Errorf("GET body = %v", status)
	}
	if _, found := status["last"]; found {
		t.Errorf("GET reports a last result without one: %v", status)
	}

	recorder = serve(updater, http.MethodPost)
	var started updateStarted
	if err := json.Unmarshal(recorder.Body.Bytes(), &started); err != nil || recorder.Code != http.StatusAccepted || !started.Requested.Equal(requested) || !started.Deadline.Equal(requested.Add(lifecycle.UpdatePendingLifetime)) {
		t.Errorf("POST: %d %s", recorder.Code, recorder.Body.String())
	}

	for _, refusal := range []error{&lifecycle.UpdateBlockedError{Block: lifecycle.UpdateBlockForeground}, lifecycle.ErrUpdatePending} {
		updater.startErr = refusal
		if recorder := serve(updater, http.MethodPost); recorder.Code != http.StatusConflict {
			t.Errorf("POST refused with %v: %d %s", refusal, recorder.Code, recorder.Body.String())
		}
	}

	updater.statusErr = errors.New("state directory is unreadable")
	updater.startErr = errors.New("cannot start the update")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if recorder := serve(updater, method); recorder.Code != http.StatusInternalServerError {
			t.Errorf("%s failing: %d %s", method, recorder.Code, recorder.Body.String())
		}
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if recorder := serve(nil, method); recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without an updater: %d", method, recorder.Code)
		}
	}
}
