package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var errEmpty = errors.New("empty response")

// skipCodes are external/environmental wire codes that move to the next model
// or skip a check rather than failing the router.
var skipCodes = map[string]bool{
	"payment_required":       true,
	"quota_exceeded":         true,
	"insufficient_quota":     true,
	"model_not_found":        true,
	"not_found":              true,
	"endpoint_not_supported": true,
	"content_policy":         true,
	"model_unavailable":      true,
	"unavailable":            true,
	"geo_blocked":            true,
	"overloaded":             true,
	"no_credential":          true,
	"provider_disabled":      true,
}

func isExhaustedCode(code string) bool {
	switch code {
	case "payment_required", "quota_exceeded", "insufficient_quota", "model_not_found", "not_found", "model_unavailable", "unavailable", "geo_blocked":
		return true
	}
	return false
}

func classifyRetryEmpty(deadline time.Time, check func() error) (string, error) {
	reason, err := classify(deadline, check)
	if err == nil || !errors.Is(err, errEmpty) {
		return reason, err
	}
	return classify(deadline, check)
}

// classify runs one check and retries a rate limit or timeout once. A
// Retry-After that would end after the scenario deadline is not waited out:
// the limit counts as a skip.
func classify(deadline time.Time, run func() error) (skipReason string, err error) {
	err = run()
	if err == nil {
		return "", nil
	}
	var wireFailure *wireError
	if !errors.As(err, &wireFailure) {
		return "", err
	}
	if wireFailure.status == 402 {
		return "payment_required", nil
	}
	code := wireFailure.normalizedCode()
	if code == "rate_limit" || code == "timeout" {
		if wireFailure.retryAfter > 0 {
			if !deadline.IsZero() && time.Now().Add(wireFailure.retryAfter).After(deadline) {
				return code, nil
			}
			time.Sleep(wireFailure.retryAfter)
		}
		retryErr := run()
		if retryErr == nil {
			return "", nil
		}
		var retryWire *wireError
		if errors.As(retryErr, &retryWire) {
			retryCode := retryWire.normalizedCode()
			if retryCode == "rate_limit" || retryCode == "timeout" || skipCodes[retryCode] {
				return retryCode, nil
			}
		}
		return "", retryErr
	}
	if skipCodes[code] {
		return code, nil
	}
	return "", err
}

// checkRunPluginEvents scans persisted router events since startTime for any
// internal plugin crash or router panic so silent 500s or uncaught Lua errors
// always fail the run.
func checkRunPluginEvents(client *httpClient, adminURL string, startTime time.Time) error {
	query := url.Values{}
	query.Set("start", startTime.UTC().Format(time.RFC3339))
	query.Set("severity", "3")
	query.Set("limit", "200")
	response, err := client.doJSON("GET", adminURL+"/api/events?"+query.Encode(), nil, nil)
	if err != nil {
		return fmt.Errorf("query events: %w", err)
	}
	var entries []struct {
		ID      int64  `json:"id"`
		Message string `json:"message"`
		Keys    []struct {
			Key   string  `json:"key"`
			Value *string `json:"value"`
		} `json:"keys"`
	}
	if err := requireOK(protocolOpenAI, response, &entries); err != nil {
		return err
	}
	for _, entry := range entries {
		keys := map[string]string{}
		for _, pair := range entry.Keys {
			if pair.Value != nil {
				keys[pair.Key] = *pair.Value
			}
		}
		code := keys["code"]
		if code == "internal_error" || code == "structural_fault" || strings.Contains(strings.ToLower(keys["error"]), "panic") {
			return fmt.Errorf("router logged internal fault event %d: %s (code=%s, error=%s)", entry.ID, entry.Message, code, keys["error"])
		}
	}
	return nil
}
