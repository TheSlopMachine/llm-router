package router

import (
	"context"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/healthcheck"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// TestResult reports the outcome of a credential or model probe.
// QuotaExceeded marks temporary exhaustion: the model is alive,
// the quota is not. Callers must not disable models over it.
// Code is the machine-readable wire code for the failure (empty on
// success); Summary is a short human string for toasts, the full error
// goes to logs.
type TestResult struct {
	OK            bool   `json:"ok"`
	Latency       int64  `json:"latency_ms"`
	Error         string `json:"error,omitempty"`
	Response      string `json:"response,omitempty"`
	QuotaExceeded bool   `json:"quota_exceeded,omitempty"`
	Code          string `json:"code,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Proxy         string `json:"proxy,omitempty"`
}

// codeModelUnavailable is the verdict code of a model its plugin reports
// unhealthy.
const codeModelUnavailable = "model_unavailable"

// ModelUnavailable reports a verdict against the model itself. Credential,
// quota, provider and transport failures never count.
func (result TestResult) ModelUnavailable() bool {
	return result.Code == codeModelUnavailable
}

// Skipped reports a probe that deliberately did not run because the model
// family or provider has no probe.
func (result TestResult) Skipped() bool {
	return result.Code == "skipped" || result.Code == "unsupported"
}

// NonTerminalFailure reports a transient or inconclusive probe failure where
// the model's availability could not be determined and warrants a later re-check.
func (result TestResult) NonTerminalFailure() bool {
	if result.OK || result.ModelUnavailable() {
		return false
	}
	if result.QuotaExceeded {
		return true
	}
	switch result.Code {
	case "unknown", "quota_exceeded", "upstream_error", "rate_limit", "timeout", "transport_error", "overloaded", "server_error":
		return true
	default:
		return false
	}
}

// TestCredential verifies one credential through the type's check_health
// handler. Types without the handler report unsupported: no live request
// runs, so probing never spends quota or triggers traffic side effects. An
// explicit unhealthy verdict disables the credential at once
// (DisabledBy="healthcheck"); unknown and handler failures change nothing.
// overrideModel is accepted for endpoint compatibility and ignored.
func (s *Service) TestCredential(ctx context.Context, providerID, credentialID string, overrideModel string) TestResult {
	resolved, err := provider.Resolve(s.providerService, ctx, providerID)
	if err != nil {
		s.debug("Probing credential fails for unknown provider",
			"provider_id", providerID, "credential_id", credentialID,
			"reason", "provider_not_found", "error", err)
		return TestResult{Error: err.Error(), Code: apierrors.ToAPIError(err).Code}
	}
	credential, err := s.credentialService.Get(ctx, credentialID)
	if err != nil {
		s.debug("Probing credential fails for missing credential",
			"provider_id", providerID, "credential_id", credentialID,
			"reason", "credential_not_found", "error", err)
		return TestResult{Error: "credential not found", Code: "not_found"}
	}
	if credential.ProviderID != providerID {
		s.debug("Probing credential fails for mismatched provider",
			"provider_id", providerID, "credential_id", credentialID,
			"reason", "credential_provider_mismatch", "detail", credential.ProviderID)
		return TestResult{Error: "credential does not belong to this provider", Code: "invalid_request_error"}
	}
	luaService := s.providerService.LuaService()
	if luaService == nil || !luaService.HasHandler(resolved.Instance.TypeKey, "test_credential") {
		s.debug("Probing credential skips unsupported test",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID,
			"reason", "test_unsupported")
		return TestResult{Error: "credential test not supported for this provider", Code: "unsupported", Summary: "credential test not supported"}
	}
	start := time.Now()
	checkCtx, cancel := context.WithTimeout(ctx, healthcheck.CheckTimeout)
	defer cancel()
	result, testError := luaService.TestCredential(checkCtx, providerID, resolved.Instance.TypeKey, credential)
	latency := time.Since(start).Milliseconds()
	if testError != nil {
		s.debug("Probing credential test fails",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID,
			"latency_ms", latency, "error", testError)
		return TestResult{Error: testError.Error(), Code: "upstream_error", Summary: "credential test failed", Latency: latency}
	}
	message := result.Message
	switch result.Status {
	case luaplugin.TestHealthy:
		s.info("Probing credential reports healthy",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID, "latency_ms", latency)
		return TestResult{OK: true, Latency: latency, Response: "healthy"}
	case luaplugin.TestLimited:
		if message == "" {
			message = "the credential is limited for now"
		}
		s.info("Probing credential reports limited",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID, "reason", message, "latency_ms", latency)
		return TestResult{Error: message, Code: "limited", Summary: "credential limited", Latency: latency, QuotaExceeded: true}
	case luaplugin.TestUnhealthy:
		if message == "" {
			message = "the credential test reports unhealthy"
		}
		s.warn("Probing credential reports unhealthy",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID, "reason", message, "latency_ms", latency)
		return TestResult{Error: message, Code: "unhealthy", Summary: "credential unhealthy", Latency: latency}
	default:
		if message == "" {
			message = "credential test inconclusive"
		}
		s.debug("Probing credential reports inconclusive result",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "credential_id", credentialID, "reason", message, "latency_ms", latency)
		return TestResult{Error: message, Code: "unknown", Summary: "credential test inconclusive", Latency: latency}
	}
}

// testFamily maps a probe endpoint onto a test family and input modality.
func testFamily(endpoint string) (string, string) {
	switch endpoint {
	case "vision", "image_input":
		return "chat", "image"
	case "audio_input":
		return "chat", "audio"
	case "file_input":
		return "chat", "file"
	case "transcription", "transcriptions":
		return "transcriptions", "audio"
	case "translation", "translations":
		return "translations", "audio"
	case "embedding", "embeddings":
		return "embeddings", "text"
	case "image", "images":
		return "images", "text"
	case "video", "videos":
		return "videos", "text"
	case "moderation", "moderations":
		return "moderations", "text"
	case "speech":
		return "speech", "text"
	}
	return "chat", "text"
}

// logProbeResult records the probe mapping outcome. Quota exhaustion stays
// visible at info so callers never mistake a live model for a dead one.
func (s *Service) logProbeResult(model models.ModelId, result TestResult) {
	arguments := []any{"model", model.String(), "latency_ms", result.Latency}
	if result.Proxy != "" {
		arguments = append(arguments, "proxy_url", result.Proxy)
	}
	switch {
	case result.OK:
		s.info("Probing model succeeds", arguments...)
	case result.QuotaExceeded:
		s.info("Probing model reports quota exhaustion",
			append(arguments, "code", result.Code, "reason", "quota_exhausted", "error", result.Error)...)
	case result.Skipped():
		s.debug("Probing model skipped",
			append(arguments, "code", result.Code, "reason", result.Summary, "error", result.Error)...)
	default:
		s.debug("Probing model fails",
			append(arguments, "code", result.Code, "reason", result.Summary, "error", result.Error)...)
	}
}

// TestModel verifies one model through the type's check_model handler.
// The plugin owns liveness payloads for every endpoint; the router owns
// resolution, timeout, latency and verdict mapping only. Types without the
// handler and built-in Go backends report unsupported with no live request.
// Manually disabled models stay testable. Probes never mutate state and
// never disable models; callers disable explicitly on ModelUnavailable
// verdicts.
func (s *Service) TestModel(ctx context.Context, modelID models.ModelId, endpoint string) TestResult {
	return s.TestModelForCredential(ctx, modelID, endpoint, "")
}

// TestModelForCredential behaves like TestModel, scoped to a single credential
// when credentialID is non-empty.
func (s *Service) TestModelForCredential(ctx context.Context, modelID models.ModelId, endpoint, credentialID string) TestResult {
	if endpoint == "" {
		endpoint = "chat"
	}
	start := time.Now()
	providerID, _, err := modelID.Parse()
	if err != nil {
		s.debug("Probing model fails for invalid model identifier",
			"model", modelID.String(), "endpoint", endpoint,
			"reason", "invalid_model_id", "error", err)
		result := TestResult{Error: err.Error(), Code: apierrors.ToAPIError(err).Code, Latency: time.Since(start).Milliseconds(), Summary: "probe failed"}
		s.logProbeResult(modelID, result)
		return result
	}
	resolved, err := provider.Resolve(s.providerService, ctx, providerID)
	if err != nil {
		s.debug("Probing model fails for unknown provider",
			"provider_id", providerID, "model", modelID.String(), "endpoint", endpoint,
			"reason", "provider_not_found", "error", err)
		result := TestResult{Error: err.Error(), Code: apierrors.ToAPIError(err).Code, Latency: time.Since(start).Milliseconds(), Summary: "probe failed"}
		s.logProbeResult(modelID, result)
		return result
	}
	if credentialID != "" {
		credential, credErr := s.credentialService.Get(ctx, credentialID)
		if credErr != nil {
			s.debug("Probing model fails for missing credential",
				"provider_id", providerID, "model", modelID.String(), "credential_id", credentialID,
				"reason", "credential_not_found", "error", credErr)
			return TestResult{Error: "credential not found", Code: "not_found", Summary: "probe failed", Latency: time.Since(start).Milliseconds()}
		}
		if credential.ProviderID != providerID {
			s.debug("Probing model fails for mismatched credential provider",
				"provider_id", providerID, "model", modelID.String(), "credential_id", credentialID,
				"reason", "credential_provider_mismatch", "detail", credential.ProviderID)
			return TestResult{Error: "credential does not belong to this provider", Code: "invalid_request_error", Summary: "probe failed", Latency: time.Since(start).Milliseconds()}
		}
	}
	if !resolved.IsLua() {
		s.debug("Probing model skips unsupported model check",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "model", modelID.String(), "endpoint", endpoint,
			"reason", "modelcheck_unsupported")
		result := TestResult{Error: "health check not supported for this provider", Code: "unsupported", Summary: "health check not supported", Latency: time.Since(start).Milliseconds()}
		s.logProbeResult(modelID, result)
		return result
	}
	luaService := s.providerService.LuaService()
	if luaService == nil || !luaService.HasHandler(resolved.Instance.TypeKey, "test_model") {
		s.debug("Probing model skips unsupported model check",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "model", modelID.String(), "endpoint", endpoint,
			"reason", "modelcheck_unsupported")
		result := TestResult{Error: "health check not supported for this provider", Code: "unsupported", Summary: "health check not supported", Latency: time.Since(start).Milliseconds()}
		s.logProbeResult(modelID, result)
		return result
	}
	checkCtx, cancel := context.WithTimeout(accounting.WithReport(ctx), healthcheck.CheckTimeout)
	defer cancel()
	metadata := luaplugin.HandlerMeta{
		ProviderID:     resolved.Instance.ID,
		TypeKey:        resolved.Instance.TypeKey,
		Model:          modelID,
		ProviderConfig: resolved.Instance.Config,
		Record: func(used luaplugin.RequestRecord) {
			accounting.ReportFrom(checkCtx).Use(resolved.Instance.ID, modelID, used)
		},
	}
	if credentialID != "" {
		metadata.AllowedCredentials = []string{credentialID}
	}
	family, input := testFamily(endpoint)
	health, checkError := luaService.TestModel(checkCtx, metadata, family, input)
	elapsed := time.Since(start)
	latency := elapsed.Milliseconds()
	recordProbe := func(statusCode int, errorType string) {
		if s.accounting == nil {
			return
		}
		if errorType == "" {
			accounting.ReportFrom(checkCtx).ServedBy(accounting.Server{ProviderID: resolved.Instance.ID, Model: modelID})
		}
		s.accounting.Record(checkCtx, models.MetricEvent{
			Timestamp:    start,
			ProviderID:   resolved.Instance.ID,
			ProviderType: resolved.Instance.TypeKey,
			Model:        modelID,
			TokenID:      "probe",
			Duration:     elapsed,
			StatusCode:   statusCode,
			ErrorType:    errorType,
		}, nil)
	}
	if checkError != nil {
		recordProbe(502, "upstream_error")
		s.debug("Probing model health check fails",
			"provider_id", providerID, "type", resolved.Instance.TypeKey, "model", modelID.String(), "endpoint", endpoint,
			"latency_ms", latency, "error", checkError)
		result := TestResult{Error: checkError.Error(), Code: "upstream_error", Summary: "health check failed", Latency: latency}
		s.logProbeResult(modelID, result)
		return result
	}
	var result TestResult
	switch health.Status {
	case luaplugin.TestHealthy:
		recordProbe(200, "")
		response := health.Sample
		if response == "" {
			response = "healthy"
		}
		result = TestResult{OK: true, Latency: latency, Response: response}
	case luaplugin.TestLimited:
		recordProbe(429, "quota_exceeded")
		reason := health.Message
		if reason == "" {
			reason = "quota exceeded, temporary"
		}
		result = TestResult{Error: reason, Code: "quota_exceeded", Summary: "quota exceeded, temporary", Latency: latency, QuotaExceeded: true}
	case luaplugin.TestUnhealthy:
		recordProbe(502, codeModelUnavailable)
		reason := health.Message
		if reason == "" {
			reason = "health check reported unhealthy"
		}
		result = TestResult{Error: reason, Code: codeModelUnavailable, Summary: "model unavailable", Latency: latency}
	case luaplugin.TestSkipped:
		reason := health.Message
		if reason == "" {
			reason = "health check skipped"
		}
		result = TestResult{Error: reason, Code: "skipped", Summary: "health check skipped", Latency: latency}
	default:
		recordProbe(502, "unknown")
		reason := health.Message
		if reason == "" {
			reason = "health check inconclusive"
		}
		result = TestResult{Error: reason, Code: "unknown", Summary: "health check inconclusive", Latency: latency}
	}
	s.logProbeResult(modelID, result)
	return result
}

// disableFailedCredentials reports whether a provider opts into automatic
// credential disables. Absent means off, matching the dashboard default:
// probes and health checks report verdicts without mutating.
func disableFailedCredentials(resolved *provider.Resolved) bool {
	if resolved == nil || resolved.Instance == nil {
		return false
	}
	return models.CredentialAutomationOn(resolved.Instance.Config)
}
