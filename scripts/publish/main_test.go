package main

import (
	"strings"
	"testing"
)

func TestCheckRunsAcceptsAnySuccessfulRun(t *testing.T) {
	runs := []workflowRun{
		{Status: "completed", Conclusion: "cancelled", URL: "first"},
		{Status: "completed", Conclusion: "success", URL: "second"},
	}
	if err := checkRuns("abc", runs); err != nil {
		t.Fatalf("checkRuns = %v, want nil", err)
	}
}

func TestCheckRunsRefusesWithoutSuccess(t *testing.T) {
	cases := []struct {
		name string
		runs []workflowRun
		want string
	}{
		{name: "no run", runs: nil, want: "no ci.yml run found"},
		{name: "running", runs: []workflowRun{{Status: "in_progress", URL: "live"}}, want: "still running"},
		{name: "running beats failed", runs: []workflowRun{
			{Status: "completed", Conclusion: "failure", URL: "old"},
			{Status: "queued", URL: "new"},
		}, want: "still running"},
		{name: "failed", runs: []workflowRun{{Status: "completed", Conclusion: "failure", URL: "broken"}}, want: "did not pass"},
		{name: "cancelled", runs: []workflowRun{{Status: "completed", Conclusion: "cancelled", URL: "stopped"}}, want: "did not pass"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := checkRuns("abc", testCase.runs)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("checkRuns = %v, want an error containing %q", err, testCase.want)
			}
		})
	}
}
