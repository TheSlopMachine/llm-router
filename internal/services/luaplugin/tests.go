package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
)

// Test statuses.
const (
	TestHealthy   = "healthy"
	TestLimited   = "limited"
	TestUnhealthy = "unhealthy"
	TestSkipped   = "skipped"
	TestUnknown   = "unknown"
)

// TestResult is the outcome of a credential or model test.
type TestResult struct {
	Status     string        `json:"status"`
	Message    string        `json:"message,omitempty"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	Sample     string        `json:"sample,omitempty"`
}

func readTestResult(results []lua.LValue, allowSkipped bool) (TestResult, error) {
	status, ok := results[0].(lua.LString)
	if !ok {
		return TestResult{}, errors.New("a test returns a status string first")
	}
	result := TestResult{Status: string(status)}
	switch result.Status {
	case TestHealthy, TestLimited, TestUnhealthy, TestUnknown:
	case TestSkipped:
		if !allowSkipped {
			return TestResult{}, fmt.Errorf("unknown test status %q", result.Status)
		}
	default:
		return TestResult{}, fmt.Errorf("unknown test status %q", result.Status)
	}
	if message, ok := results[1].(lua.LString); ok {
		result.Message = string(message)
	}
	return result, nil
}

// TestCredential runs test_credential for one credential and applies its
// effect: a limited credential without a meter reading is blocked, an
// unhealthy one is rejected.
func (s *Service) TestCredential(ctx context.Context, providerID, typeKey string, credential *models.Credential) (TestResult, error) {
	pluginRecord, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return TestResult{}, err
	}
	if !provider.TestCredential {
		return TestResult{}, fmt.Errorf("provider key %q, test_credential: %w", typeKey, ErrEndpointNotSupported)
	}
	instance, err := s.instanceFor(ctx, providerID, typeKey, nil)
	if err != nil {
		return TestResult{}, err
	}
	var result TestResult
	err = s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: typeKey, instance: instance, kind: kindTest, timeout: testTimeout, label: "test_credential"}, func(inv *invocation) error {
		changed := inv.service.limiter.waitChange()
		release, ok := inv.acquireCredential(credential)
		if !ok {
			deadline := time.Now()
			if provider.Credentials != nil {
				deadline = deadline.Add(provider.Credentials.Queue)
			}
			for !ok && inv.waitForSlot(changed, deadline) {
				changed = inv.service.limiter.waitChange()
				release, ok = inv.acquireCredential(credential)
			}
			if !ok {
				result = TestResult{Status: TestUnknown, Message: "the credential is busy"}
				return nil
			}
		}
		defer release()
		results, err := inv.callFunction(inv.functions.testCredential, 3, inv.ctxValue(), inv.credentialValue(credential, ""))
		if err != nil {
			return err
		}
		result, err = readTestResult(results, false)
		if err != nil {
			return &crashError{cause: "test_credential: " + err.Error()}
		}
		if results[2] != lua.LNil {
			wait, err := luavalue.DurationValue(results[2])
			if err != nil {
				return &crashError{cause: "test_credential: retry_after must be a duration"}
			}
			result.RetryAfter = wait
		}
		switch result.Status {
		case TestLimited:
			if len(inv.observed) == 0 {
				if err := inv.block(credential.ID, "", "", min(result.RetryAfter, maxBlockDuration), truncateText(result.Message, maxStatusText), luaerror.CodeRateLimit); err != nil {
					return err
				}
			}
		case TestUnhealthy:
			reason := result.Message
			if reason == "" {
				reason = "credential test fails"
			}
			inv.reject(credential.ID, truncateText(reason, maxStatusText))
		}
		return nil
	})
	return result, err
}

// TestModel runs test_model in probe mode: verdicts never block, reject or
// stick.
func (s *Service) TestModel(ctx context.Context, meta HandlerMeta, family, input string) (TestResult, error) {
	pluginRecord, provider, err := s.ProviderDescriptor(meta.TypeKey)
	if err != nil {
		return TestResult{}, err
	}
	if !provider.TestModel {
		return TestResult{}, fmt.Errorf("provider key %q, test_model: %w", meta.TypeKey, ErrEndpointNotSupported)
	}
	instance, err := s.instanceFor(ctx, meta.ProviderID, meta.TypeKey, meta.ProviderConfig)
	if err != nil {
		return TestResult{}, err
	}
	if input == "" {
		input = "text"
	}
	var result TestResult
	var record RequestRecord
	err = s.run(callSpec{
		ctx: ctx, record: pluginRecord, providerKey: meta.TypeKey, instance: instance, kind: kindTest, timeout: testTimeout,
		route: meta.route("test_model", family), allowed: meta.AllowedCredentials, restricted: meta.AllowedCredentials != nil,
		probe: true, label: "test_model",
	}, func(inv *invocation) error {
		defer func() { record = inv.requestRecord(inv.media.ReplyRecord) }()
		model := map[string]any{"name": meta.Model.Name(), "family": family, "input": input}
		results, err := inv.callFunction(inv.functions.testModel, 4, inv.ctxValue(), inv.push(model))
		if err != nil {
			return err
		}
		result, err = readTestResult(results, true)
		if err != nil {
			return &crashError{cause: "test_model: " + err.Error()}
		}
		if sample, ok := results[2].(lua.LString); ok {
			result.Sample = truncateText(string(sample), maxStatusText)
		}
		if results[3] != lua.LNil {
			usage, reported := parseUsageTable(inv.sb.L, results[3], "test_model: usage")
			inv.media.Usage = usage
			inv.media.Cost = reported
		}
		return nil
	})
	if meta.Record != nil && (err == nil || record.CredentialID != "" || record.Exit != "") {
		meta.Record(record)
	}
	return result, err
}

var proxySchemes = map[string]bool{"http": true, "https": true, "socks4": true, "socks5": true}

// FetchProxies runs one proxy source.
func (s *Service) FetchProxies(ctx context.Context, sourceKey string) ([]proxypool.Candidate, error) {
	s.mu.RLock()
	pluginRecord, ok := s.sources[sourceKey]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("proxy source %q is not installed", sourceKey)
	}
	key := sourceKey[strings.LastIndex(sourceKey, ":")+1:]
	var candidates []proxypool.Candidate
	err := s.run(callSpec{ctx: ctx, record: pluginRecord, sourceKey: key, kind: kindProxyFetch, timeout: proxyFetchTimeout, label: "fetch"}, func(inv *invocation) error {
		declaration := inv.sb.declared.proxySources[key]
		if declaration == nil {
			return fmt.Errorf("plugin %q declares no proxy source %q", pluginRecord.ID, key)
		}
		results, err := inv.callFunction(declaration.fetch, 1, inv.ctxValue())
		if err != nil {
			return err
		}
		var rows []struct {
			URL     string `json:"url"`
			Country string `json:"country"`
		}
		if results[0] != lua.LNil {
			if table, ok := results[0].(*lua.LTable); ok && luavalue.TableShape(table) != luavalue.ShapeObject {
				if key, _ := table.Next(lua.LNil); key == lua.LNil {
					candidates = []proxypool.Candidate{}
					return nil
				}
			}
			if err := decodeLuaJSON(results[0], &rows); err != nil {
				return &crashError{cause: "fetch returns invalid rows: " + err.Error()}
			}
		}
		candidates = make([]proxypool.Candidate, 0, len(rows))
		for _, row := range rows {
			parsed, err := url.Parse(row.URL)
			if err != nil || !proxySchemes[parsed.Scheme] || parsed.Host == "" {
				continue
			}
			candidates = append(candidates, proxypool.Candidate{URL: row.URL, Country: strings.ToUpper(row.Country)})
		}
		return nil
	})
	return candidates, err
}
