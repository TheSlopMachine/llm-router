package shared

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestSnapshotChecksRefuseUnusableFiles(t *testing.T) {
	for _, testCase := range []struct {
		label string
		check func([]byte) error
		good  string
		bad   []string
	}{
		{"ranking", checkRankingSnapshot, "rank,id,name,openrouter_id,hf_id\n1,a,A,a,a\n", []string{"", "rank,id\n1,a\n", "rank,id,name,openrouter_id,hf_id\n"}},
		{"prices", checkPriceSnapshot, `{"data":[{"pricing":{"prompt":"0.1"}}]}`, []string{"<html>", `{"data":[]}`}},
		{"rates", checkRateSnapshot, `<E><Cube><Cube time="2026-12-21"><Cube currency="USD" rate="1"/></Cube></Cube></E>`, []string{"text", "<E><Cube></Cube></E>"}},
	} {
		if err := testCase.check([]byte(testCase.good)); err != nil {
			t.Errorf("%s: good file refused: %v", testCase.label, err)
		}
		for _, body := range testCase.bad {
			if testCase.check([]byte(body)) == nil {
				t.Errorf("%s: accepted %q", testCase.label, body)
			}
		}
	}
}

func TestDownloadSnapshotRetriesTransientStatus(t *testing.T) {
	statuses := []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusOK}
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		status := statuses[attempts]
		attempts++
		writer.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = writer.Write([]byte("ok"))
		}
	}))
	defer server.Close()

	var sleeps []time.Duration
	body, err := downloadSnapshotWithClient(server.Client(), server.URL, func(delay time.Duration) {
		sleeps = append(sleeps, delay)
	})
	if err != nil {
		t.Fatalf("download failed: %v", err)
	}
	if string(body) != "ok" {
		t.Fatalf("body = %q, want %q", body, "ok")
	}
	wantSleeps := []time.Duration{time.Second, 2 * time.Second}
	if !slices.Equal(sleeps, wantSleeps) {
		t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
	}
}

func TestDownloadSnapshotStopsOnPermanentStatus(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts++
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	var sleeps []time.Duration
	if _, err := downloadSnapshotWithClient(server.Client(), server.URL, func(delay time.Duration) {
		sleeps = append(sleeps, delay)
	}); err == nil {
		t.Fatal("expected error for 404")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if len(sleeps) != 0 {
		t.Fatalf("sleeps = %v, want none", sleeps)
	}
}

func TestDownloadSnapshotFailsAfterMaxAttempts(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts++
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	var sleeps []time.Duration
	if _, err := downloadSnapshotWithClient(server.Client(), server.URL, func(delay time.Duration) {
		sleeps = append(sleeps, delay)
	}); err == nil {
		t.Fatal("expected error after exhausting retries")
	}
	if attempts != snapshotDownloadAttempts {
		t.Fatalf("attempts = %d, want %d", attempts, snapshotDownloadAttempts)
	}
	wantSleeps := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if !slices.Equal(sleeps, wantSleeps) {
		t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
	}
}
