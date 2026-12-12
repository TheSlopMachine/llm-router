package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	statusPass           = "PASS"
	statusExpectedReject = "EXPECTED_REJECT"
	statusFail           = "FAIL"
	statusSkip           = "SKIP"
)

type result struct {
	provider string
	model    string
	target   string
	status   string
	reason   string
	latency  time.Duration
}

type report struct {
	results []result
}

func (r *report) add(provider, model, target, status, reason string, latency time.Duration) {
	r.results = append(r.results, result{
		provider: provider,
		model:    model,
		target:   target,
		status:   status,
		reason:   reason,
		latency:  latency,
	})
}

// merge appends the results of another report.
func (r *report) merge(other *report) {
	r.results = append(r.results, other.results...)
}

func (r *report) skipReason(provider, target string) (string, bool) {
	for _, item := range r.results {
		if item.provider == provider && item.target == target && item.status == statusSkip {
			return item.reason, true
		}
	}
	return "", false
}

func (r *report) print() {
	current := ""
	for _, item := range r.results {
		if item.provider != current {
			current = item.provider
			fmt.Printf("== %s\n", current)
		}
		line := fmt.Sprintf("  %-24s %-28s %s", item.target, item.model, item.status)
		if item.reason != "" {
			line += fmt.Sprintf(" (%s)", item.reason)
		}
		if item.status == statusPass || item.status == statusExpectedReject {
			line += fmt.Sprintf(" [%s]", item.latency.Round(time.Millisecond))
		}
		fmt.Println(strings.TrimRight(line, " "))
	}
	var passed, expectedReject, failed, skipped int
	for _, item := range r.results {
		switch item.status {
		case statusPass:
			passed++
		case statusExpectedReject:
			expectedReject++
		case statusFail:
			failed++
		default:
			skipped++
		}
	}
	fmt.Printf("summary: %d passed, %d expected_reject, %d failed, %d skipped\n", passed, expectedReject, failed, skipped)
}

func (r *report) failed() bool {
	for _, item := range r.results {
		if item.status == statusFail {
			return true
		}
	}
	return false
}
