package luaplugin

import (
	"context"
	"fmt"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	lua "github.com/yuin/gopher-lua"
)

// Health-check cooldown bounds for the healthcheck_cooldown registration
// value. Absent means DefaultHealthCooldown.
const (
	DefaultHealthCooldown = 5 * time.Minute
	MinHealthCooldown     = time.Minute
	MaxHealthCooldown     = 24 * time.Hour
)

// HealthStatus is the verdict of a check_health handler call.
type HealthStatus string

// Health verdicts: healthy keeps the credential, unhealthy disables it,
// unknown (and any handler failure) changes nothing.
const (
	HealthHealthy   HealthStatus = "healthy"
	HealthUnhealthy HealthStatus = "unhealthy"
	HealthUnknown   HealthStatus = "unknown"
)

// parseHealthCooldown validates one registration's healthcheck_cooldown
// value: a whole number of seconds within [MinHealthCooldown,
// MaxHealthCooldown]. Out-of-range and mistyped values reject the plugin
// at install: a typo'd cooldown must never deploy as a silent default.
func parseHealthCooldown(v lua.LValue, typeKey string) (time.Duration, error) {
	n, ok := v.(lua.LNumber)
	if !ok {
		return 0, fmt.Errorf("plugin type %q: healthcheck_cooldown must be a number of seconds", typeKey)
	}
	if float64(n) != float64(int64(n)) {
		return 0, fmt.Errorf("plugin type %q: healthcheck_cooldown must be whole seconds", typeKey)
	}
	d := time.Duration(int64(n)) * time.Second
	if d < MinHealthCooldown || d > MaxHealthCooldown {
		return 0, fmt.Errorf("plugin type %q: healthcheck_cooldown %s out of range [%s, %s]", typeKey, d, MinHealthCooldown, MaxHealthCooldown)
	}
	return d, nil
}

// HealthTrigger receives failed attempt identities for detached
// health-check dispatch. Implemented by the healthcheck service; kept as
// an interface here so the call direction never cycles.
type HealthTrigger interface {
	SuspectFailed(pluginID, typeKey, credentialID string)
}

// keyBlamelessCodes are the failure codes a key never causes: the client
// request, the model or the endpoint is at fault.
var keyBlamelessCodes = map[string]bool{
	apierrors.CodeInvalidRequest:      true,
	apierrors.CodeContextLength:       true,
	apierrors.CodeNotFound:            true,
	apierrors.CodeModelNotFound:       true,
	apierrors.CodeEndpointUnsupported: true,
	apierrors.CodeModelUnavailable:    true,
}

// suspectsCredentials reports whether a failed call may blame the keys the
// plugin read: a terminal provider error that the client, the model or the
// endpoint did not cause, on a call the client did not cancel, before any
// stream output reached the client. Plugin crashes blame the plugin.
func (ctx *executionContext) suspectsCredentials(err error) bool {
	var providerError *models.ProviderError
	if !isTerminalProviderError(err, &providerError) {
		return false
	}
	if ctx.goCtx != nil && ctx.goCtx.Err() != nil {
		return false
	}
	if ctx.streamDelivered() {
		return false
	}
	return !keyBlamelessCodes[providerError.Code]
}

// recordReadCredential remembers a credential handed to the plugin in this
// execution.
func (ctx *executionContext) recordReadCredential(credentialID string) {
	ctx.readCredentialsMu.Lock()
	defer ctx.readCredentialsMu.Unlock()
	if ctx.readCredentials == nil {
		ctx.readCredentials = map[string]struct{}{}
	}
	ctx.readCredentials[credentialID] = struct{}{}
}

// readCredentialIDs returns the credentials handed to the plugin in this
// execution.
func (ctx *executionContext) readCredentialIDs() []string {
	ctx.readCredentialsMu.Lock()
	defer ctx.readCredentialsMu.Unlock()
	identifiers := make([]string, 0, len(ctx.readCredentials))
	for credentialID := range ctx.readCredentials {
		identifiers = append(identifiers, credentialID)
	}
	return identifiers
}

// HealthCooldown resolves the health-check cooldown for one type key:
// the per-type registration value when present, DefaultHealthCooldown
// otherwise. Unknown types fall back to the default: a struggling store
// never blocks traffic.
func (s *Service) HealthCooldown(typeKey string) time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if record, ok := s.registry[typeKey]; ok {
		if secs, ok := record.HealthCooldown[typeKey]; ok {
			return time.Duration(secs) * time.Second
		}
	}
	return DefaultHealthCooldown
}

// CheckHealth invokes the check_health handler for one credential and
// returns its verdict. Missing handler reports ErrHandlerNotFound (the
// type never health-checks). Invalid verdict shapes become
// PluginInternalError and change nothing: only an explicit "unhealthy"
// may disable.
// providerConfig rides ctx.provider_config like every other handler's, so a
// health probe goes through the provider's selected proxy pool.
func (s *Service) CheckHealth(goCtx context.Context, typeKey string, credential *models.Credential, providerConfig map[string]any) (HealthStatus, string, error) {
	record, err := s.Lookup(typeKey)
	if err != nil {
		s.logLookupFailed(typeKey, string(HandlerCheckHealth), err)
		return "", "", err
	}
	var status HealthStatus
	var message string
	err = s.handlerCall(goCtx, record, typeKey, string(HandlerCheckHealth), func(L *lua.LState) {
		L.Push(ctxTable(L, "", providerConfig))
		L.Push(credentialTable(L, credential))
	}, 1, func(L *lua.LState) error {
		table, ok := L.Get(-1).(*lua.LTable)
		if !ok {
			s.recordCrash(record.ID, typeKey, "check_health must return a table")
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: "check_health must return a table"}
		}
		raw, ok := table.RawGetString("status").(lua.LString)
		if !ok {
			s.recordCrash(record.ID, typeKey, "check_health table needs a status string")
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: "check_health table needs a status string"}
		}
		switch HealthStatus(raw) {
		case HealthHealthy, HealthUnhealthy, HealthUnknown:
			status = HealthStatus(raw)
		default:
			s.recordCrash(record.ID, typeKey, "check_health has unknown status")
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: fmt.Sprintf("check_health has unknown status %q", string(raw))}
		}
		if mv := table.RawGetString("message"); mv != lua.LNil {
			ms, ok := mv.(lua.LString)
			if !ok {
				s.recordCrash(record.ID, typeKey, "check_health message must be a string")
				return &models.PluginInternalError{PluginID: record.ID, TypeKey: typeKey, Cause: "check_health message must be a string"}
			}
			message = string(ms)
		}
		return nil
	}, nil)
	if err != nil {
		return "", "", err
	}
	s.logHealthVerdict(record.ID, typeKey, credential, status, message)
	return status, message, nil
}

// logHealthVerdict records a valid health verdict at debug level with
// credential context. Variable detail travels in reason, never in text.
func (s *Service) logHealthVerdict(pluginID, typeKey string, credential *models.Credential, status HealthStatus, message string) {
	logger := s.getLogger()
	if logger == nil {
		return
	}
	credentialID := ""
	if credential != nil {
		credentialID = credential.ID
	}
	arguments := []any{"plugin_id", pluginID, "type", typeKey, "cred_id", credentialID, "status", string(status)}
	if message != "" {
		arguments = append(arguments, "reason", message)
	}
	logger.Debug("Credential health verdict", arguments...)
}
