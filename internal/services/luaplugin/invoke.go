package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// callKind is ctx.kind.
type callKind string

const (
	kindRequest    callKind = "request"
	kindTest       callKind = "test"
	kindJob        callKind = "job"
	kindLifecycle  callKind = "lifecycle"
	kindView       callKind = "view"
	kindProxyFetch callKind = "proxy_fetch"
)

// Call timeouts per kind.
const (
	requestTimeout    = pluginspec.RequestTimeout
	testTimeout       = pluginspec.TestTimeout
	lifecycleTimeout  = pluginspec.LifecycleTimeout
	viewTimeout       = pluginspec.ViewTimeout
	proxyFetchTimeout = pluginspec.ProxyFetchTimeout
	hookTimeout       = 60 * time.Second
)

// Route is ctx.route.
type Route struct {
	ModelID string
	Family  string
	Handler string
	TokenID string
	Origin  string
}

// Session is ctx.session.
type Session struct {
	ID       string
	CacheKey string
}

// callSpec describes one call into a plugin.
type callSpec struct {
	ctx         context.Context
	record      *PluginRecord
	providerKey string
	sourceKey   string
	instance    *models.ProviderInstance
	kind        callKind
	timeout     time.Duration
	route       *Route
	session     *Session
	event       map[string]any
	locale      string
	// allowed is the router token allow-list of credentials. restricted
	// false means every credential.
	allowed    []string
	restricted bool
	probe      bool
	label      string
	// pluginLevel runs a plugin hook: the provider functions load, but
	// ctx.provider is absent.
	pluginLevel bool
	// reply is the writer of a chat or responses call.
	reply *replyWriter
	// view is the session of a view call.
	view *viewSession
}

// PluginError is a typed error a plugin raised.
type PluginError struct {
	PluginID string
	TypeKey  string
	Err      *luaerror.Error
}

func (e *PluginError) Error() string { return e.Err.Error() }

// ProviderError renders the error for API clients.
func (e *PluginError) ProviderError() *models.ProviderError {
	return toProviderError(e.Err)
}

// Unwrap exposes the API shape to errors.As.
func (e *PluginError) Unwrap() error { return e.ProviderError() }

// errorCodes map error codes to router wire codes.
var errorCodes = map[string]string{
	luaerror.CodeInvalidRequest: apierrors.CodeInvalidRequest,
	luaerror.CodeContextLength:  apierrors.CodeContextLength,
	luaerror.CodeAuthentication: apierrors.CodeAuthenticationError,
	luaerror.CodePayment:        apierrors.CodePaymentRequired,
	luaerror.CodePermission:     apierrors.CodePermissionDenied,
	luaerror.CodeModelNotFound:  apierrors.CodeModelNotFound,
	luaerror.CodeRateLimit:      apierrors.CodeRateLimit,
	luaerror.CodeQuota:          apierrors.CodeInsufficientQuota,
	luaerror.CodeOverloaded:     apierrors.CodeOverloaded,
	luaerror.CodeTimeout:        apierrors.CodeTimeout,
	luaerror.CodeUnavailable:    apierrors.CodeUnavailable,
	luaerror.CodeUpstream:       apierrors.CodeUpstreamError,
}

func toProviderError(e *luaerror.Error) *models.ProviderError {
	code, ok := errorCodes[e.Code]
	if !ok {
		code = apierrors.CodeUpstreamError
	}
	result := &models.ProviderError{StatusCode: e.Status, Message: e.Message, Code: code, Param: e.Param}
	if e.HasRetryAfter {
		seconds := int(e.RetryAfter.Round(time.Second) / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		result.Headers = map[string]string{"Retry-After": fmt.Sprint(seconds)}
	}
	return result
}

// invocation is one running call into a plugin.
type invocation struct {
	service      *Service
	sb           *sandbox
	ctx          context.Context
	kind         callKind
	record       *PluginRecord
	providerKey  string
	provider     *ProviderDescriptor
	functions    *providerFunctions
	instance     *models.ProviderInstance
	settings     map[string]any
	route        *Route
	session      *Session
	event        map[string]any
	locale       string
	allowed      []string
	restricted   bool
	probe        bool
	label        string
	pluginLevel  bool
	reply        *replyWriter
	view         *viewSession
	closersMutex sync.Mutex
	closers      []func()
	secrets      map[string]bool
	used         map[string]*models.Credential
	started      time.Time
	// ctxValueCache, clientCache and attempts belong to the call.
	ctxValueCache lua.LValue
	clientCache   lua.LValue
	attempts      []*attemptState
	sockets       int
	// exits are the proxy exits handed to the plugin, by id.
	exits map[string]*proxyExit
	// heldLocks are the named locks this call holds.
	heldLocks map[string]bool
	// cancel ends the call context. keepContext hands it to a pass-through
	// body, which ends the context when the router closes it.
	cancel       context.CancelFunc
	keepContext  bool
	passThroughs []io.Closer
	// observed lists the meter scopes the call recorded a reading for.
	observed []MeterScope
	// billing holds the billing kinds the call set, by credential.
	billing map[string]string
	// media counts what a media handler produced.
	media     RequestRecord
	blobScope *blobstore.Scope
}

func (inv *invocation) onClose(closer func()) {
	inv.closersMutex.Lock()
	inv.closers = append(inv.closers, closer)
	inv.closersMutex.Unlock()
}

func (inv *invocation) close() {
	inv.closersMutex.Lock()
	closers := inv.closers
	inv.closers = nil
	inv.closersMutex.Unlock()
	for i := len(closers) - 1; i >= 0; i-- {
		closers[i]()
	}
}

// providerID returns the provider instance id, or "".
func (inv *invocation) providerID() string {
	if inv.instance == nil {
		return ""
	}
	return inv.instance.ID
}

// rememberSecrets adds the string values of credential data to redaction.
func (inv *invocation) rememberSecrets(data map[string]any) {
	var visit func(value any)
	visit = func(value any) {
		switch typed := value.(type) {
		case string:
			if len(typed) >= 8 {
				inv.secrets[typed] = true
			}
		case map[string]any:
			for _, item := range typed {
				visit(item)
			}
		case []any:
			for _, item := range typed {
				visit(item)
			}
		}
	}
	visit(data)
}

// redact replaces remembered secrets in text.
func (inv *invocation) redact(text string) string {
	for secret := range inv.secrets {
		if strings.Contains(text, secret) {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func bucketKey(record *PluginRecord, part string) string {
	return record.ID + "@" + record.Version + "\x00" + part
}

// bucketWarm keeps the newest idle state of an enabled provider.
func (s *Service) bucketWarm(bucket string) bool {
	_, part, ok := strings.Cut(bucket, "\x00")
	if !ok || strings.HasPrefix(part, "source:") || part == "plugin" {
		return false
	}
	s.mu.RLock()
	_, enabled := s.registry[part]
	s.mu.RUnlock()
	return enabled
}

// programFor compiles the record once per version.
func (s *Service) programFor(record *PluginRecord) (*program, error) {
	key := record.ID + "@" + record.Version
	s.mu.RLock()
	cached, ok := s.programs[key]
	s.mu.RUnlock()
	if ok {
		return cached, nil
	}
	compiled, err := newProgram(record.ID, record.Source, record.Libraries)
	if err != nil {
		return nil, err
	}
	compiled.descriptor = record.Descriptor
	s.mu.Lock()
	if s.programs == nil {
		s.programs = map[string]*program{}
	}
	// An in-flight call may still hold a record that rebuild already
	// replaced. Cache only the version the registry currently serves.
	live := s.programVersionLive(record)
	if live {
		s.programs[key] = compiled
	}
	s.mu.Unlock()
	if !live {
		s.pruneCompileCache()
	}
	return compiled, nil
}

// programVersionLive reports whether record is the installed version of
// its plugin. Caller holds s.mu.
func (s *Service) programVersionLive(record *PluginRecord) bool {
	for _, current := range s.registry {
		if current.ID == record.ID && current.Version == record.Version {
			return true
		}
	}
	return false
}

// dropPrograms removes every cached compiled program belonging to pluginID.
func (s *Service) dropPrograms(pluginID string) {
	prefix := pluginID + "@"
	s.mu.Lock()
	for key := range s.programs {
		if strings.HasPrefix(key, prefix) {
			delete(s.programs, key)
		}
	}
	s.mu.Unlock()
	s.pruneCompileCache()
}

// Close releases the state.
func (sb *sandbox) Close() {
	if !sb.L.IsClosed() {
		sb.L.Close()
	}
}

// run executes body on a pooled state of the plugin. body pushes the
// function and its arguments and calls inv.call.
func (s *Service) run(spec callSpec, body func(inv *invocation) error) (resultError error) {
	s.closeMu.Lock()
	if s.closed.Load() {
		s.closeMu.Unlock()
		return errors.New("the plugin service is closed")
	}
	s.runs.Add(1)
	s.closeMu.Unlock()
	defer s.runs.Done()
	record := spec.record
	part := "plugin"
	switch {
	case spec.providerKey != "":
		part = spec.providerKey
	case spec.sourceKey != "":
		part = "source:" + spec.sourceKey
	}
	bucket := bucketKey(record, part)
	sb, ok := s.pool.Acquire(bucket)
	if !ok {
		compiled, err := s.programFor(record)
		if err != nil {
			s.recordCrash(record.ID, spec.providerKey, "compile: "+err.Error())
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: spec.providerKey, Cause: "compile: " + err.Error()}
		}
		sb, err = s.newSandbox(compiled, loadPooled)
		if err != nil {
			s.recordCrash(record.ID, spec.providerKey, "load: "+err.Error())
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: spec.providerKey, Cause: "load: " + err.Error()}
		}
	}
	timeout := spec.timeout
	if timeout <= 0 {
		timeout = requestTimeout
	}
	parent := spec.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	inv := &invocation{
		service:     s,
		sb:          sb,
		ctx:         ctx,
		cancel:      cancel,
		kind:        spec.kind,
		record:      record,
		providerKey: spec.providerKey,
		instance:    spec.instance,
		route:       spec.route,
		session:     spec.session,
		event:       spec.event,
		locale:      NormalizeLocale(spec.locale),
		allowed:     spec.allowed,
		restricted:  spec.restricted,
		probe:       spec.probe,
		label:       spec.label,
		pluginLevel: spec.pluginLevel,
		reply:       spec.reply,
		view:        spec.view,
		secrets:     map[string]bool{},
		used:        map[string]*models.Credential{},
		billing:     map[string]string{},
		started:     time.Now(),
		exits:       map[string]*proxyExit{},
		heldLocks:   map[string]bool{},
	}
	if spec.providerKey != "" {
		inv.provider = record.Provider(spec.providerKey)
		if declaration, ok := sb.declared.providers[spec.providerKey]; ok {
			inv.functions = declaration.functions
		}
		if inv.provider == nil || inv.functions == nil {
			sb.Close()
			return fmt.Errorf("plugin %q does not declare provider %q", record.ID, spec.providerKey)
		}
		settings, err := s.mergedSettings(inv.provider, spec.instance)
		if err != nil {
			sb.Close()
			return err
		}
		inv.settings = settings
		inv.rememberSettingSecrets()
	}
	keep := true
	sb.call = inv
	sb.L.SetContext(ctx)
	defer func() {
		if recovered := recover(); recovered != nil {
			keep = false
			// A Lua error raised by a nested plugin function while Go code
			// of the router drives the call, such as credentials.validate
			// inside a dashboard save, is a plugin failure, not a fault.
			if apiError, ok := recovered.(*lua.ApiError); ok {
				resultError = s.classify(inv, apiError)
			} else {
				cause := fmt.Sprintf("router fault: %v\n%s", recovered, debug.Stack())
				s.recordCrash(record.ID, spec.providerKey, cause)
				resultError = &models.PluginInternalError{PluginID: record.ID, TypeKey: spec.providerKey, Cause: "router fault"}
			}
		}
		inv.close()
		if resultError != nil {
			for _, body := range inv.passThroughs {
				body.Close()
			}
		}
		if !inv.keepContext || resultError != nil {
			cancel()
		}
		sb.call = nil
		if !sb.L.IsClosed() {
			sb.L.RemoveContext()
			sb.L.SetTop(0)
		}
		if !keep || sb.L.IsClosed() {
			sb.Close()
			return
		}
		limits := s.limits()
		size := sb.L.MemoryEstimate()
		if size > limits.StateRetained {
			size = sb.L.LiveBytes()
		}
		if size > limits.StateRetained {
			s.getLogger().Debug("Plugin state keeps too much memory", "plugin", record.ID, "type", spec.providerKey, "count", size)
			sb.Close()
			return
		}
		if s.closed.Load() {
			sb.Close()
			return
		}
		s.pool.Return(bucket, record.ID, sb, size)
	}()
	err := body(inv)
	if err == nil {
		return nil
	}
	var crash *crashError
	if errors.As(err, &crash) {
		keep = !crash.closeState
	}
	return s.classify(inv, err)
}

// crashError marks a failure that discards the state.
type crashError struct {
	cause      string
	closeState bool
}

func (e *crashError) Error() string { return e.cause }

// call runs the function below nargs arguments with the call's deadline.
func (inv *invocation) call(nargs, nret int) error {
	return inv.sb.L.PCall(nargs, nret, nil)
}

// classify turns a call failure into the error the router handles.
func (s *Service) classify(inv *invocation, err error) error {
	record := inv.record
	var apiError *lua.ApiError
	if !errors.As(err, &apiError) {
		var crash *crashError
		if errors.As(err, &crash) {
			s.recordCrash(record.ID, inv.providerKey, inv.redact(crash.cause))
			return &models.PluginInternalError{PluginID: record.ID, TypeKey: inv.providerKey, Cause: inv.redact(crash.cause)}
		}
		return err
	}
	if lua.IsMemoryLimitError(err) {
		inv.sb.Close()
		cause := "memory_limit: " + apiError.Object.String()
		s.recordCrash(record.ID, inv.providerKey, cause)
		return &models.PluginInternalError{PluginID: record.ID, TypeKey: inv.providerKey, Cause: cause}
	}
	if typed, ok := luaerror.From(apiError.Object); ok {
		if typed.Code == luaerror.CodeCancelled {
			if inv.ctx.Err() != nil && errors.Is(inv.ctx.Err(), context.DeadlineExceeded) {
				return &PluginError{PluginID: record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeTimeout, "the plugin call ran out of time")}
			}
			return context.Canceled
		}
		return &PluginError{PluginID: record.ID, TypeKey: inv.providerKey, Err: typed}
	}
	cause := inv.redact(lua.LVAsString(apiError.Object))
	if apiError.StackTrace != "" {
		cause += "\n" + apiError.StackTrace
	}
	if inv.ctx.Err() != nil && strings.Contains(cause, "context") {
		if errors.Is(inv.ctx.Err(), context.DeadlineExceeded) {
			return &PluginError{PluginID: record.ID, TypeKey: inv.providerKey, Err: luaerror.New(luaerror.CodeTimeout, "the plugin call ran out of time")}
		}
		return context.Canceled
	}
	inv.sb.Close()
	s.recordCrash(record.ID, inv.providerKey, cause)
	return &models.PluginInternalError{PluginID: record.ID, TypeKey: inv.providerKey, Cause: cause}
}

// mergedSettings lays saved settings over the declared defaults and opens
// the sealed secret settings.
func (s *Service) mergedSettings(provider *ProviderDescriptor, instance *models.ProviderInstance) (map[string]any, error) {
	settings := map[string]any{}
	if provider.Settings != nil {
		for key, value := range provider.Settings.Defaults {
			settings[key] = value
		}
	}
	if instance != nil {
		for key, value := range ProviderSettings(instance.Config) {
			settings[key] = value
		}
	}
	if provider.Settings == nil {
		return settings, nil
	}
	for _, key := range provider.Settings.Secrets {
		if err := openSetting(settings, key); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

// openSettings returns a copy of saved settings with every sealed value in
// clear. A migration needs it: the new version may no longer declare a
// setting the old one stored as a secret.
func openSettings(saved map[string]any) (map[string]any, error) {
	settings := maps.Clone(saved)
	for key := range saved {
		if err := openSetting(settings, key); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

func openSetting(settings map[string]any, key string) error {
	text, ok := settings[key].(string)
	if !ok || !strings.HasPrefix(text, credentialcipher.SealedPrefix) {
		return nil
	}
	cipher, err := credentialcipher.Current()
	if err != nil {
		return fmt.Errorf("open secret setting %q: %w", key, err)
	}
	plain, err := cipher.Open(text)
	if err != nil {
		return fmt.Errorf("open secret setting %q: %w", key, err)
	}
	settings[key] = string(plain)
	return nil
}

// sealSettings returns a copy of settings with the secret settings sealed
// for storage.
func sealSettings(provider *ProviderDescriptor, settings map[string]any) (map[string]any, error) {
	sealed := make(map[string]any, len(settings))
	for key, value := range settings {
		sealed[key] = value
	}
	if provider.Settings == nil {
		return sealed, nil
	}
	for _, key := range provider.Settings.Secrets {
		text, ok := sealed[key].(string)
		if !ok || text == "" {
			continue
		}
		cipher, err := credentialcipher.Current()
		if err != nil {
			return nil, fmt.Errorf("seal secret setting %q: %w", key, err)
		}
		value, err := cipher.Seal([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("seal secret setting %q: %w", key, err)
		}
		sealed[key] = value
	}
	return sealed, nil
}

func (inv *invocation) rememberSettingSecrets() {
	if inv.provider.Settings == nil {
		return
	}
	for _, key := range inv.provider.Settings.Secrets {
		if text, ok := inv.settings[key].(string); ok && len(text) >= 8 {
			inv.secrets[text] = true
		}
	}
}

// push builds the Lua value of a Go value in the call's state.
func (inv *invocation) push(value any) lua.LValue {
	return luavalue.FromGo(inv.sb.L, value)
}

// callFunction runs a declared function with Go arguments and returns its
// results as Lua values.
func (inv *invocation) callFunction(function *lua.LFunction, results int, arguments ...lua.LValue) ([]lua.LValue, error) {
	L := inv.sb.L
	if function == nil {
		return nil, errors.New("the plugin does not declare this function")
	}
	top := L.GetTop()
	L.Push(function)
	for _, argument := range arguments {
		L.Push(argument)
	}
	if err := inv.call(len(arguments), results); err != nil {
		L.SetTop(top)
		return nil, err
	}
	values := make([]lua.LValue, 0, results)
	for i := top + 1; i <= L.GetTop(); i++ {
		values = append(values, L.Get(i))
	}
	L.SetTop(top)
	return values, nil
}

// statusForError picks the HTTP status of a router error.
func statusForError(err error) int {
	var pluginError *PluginError
	if errors.As(err, &pluginError) {
		return pluginError.Err.Status
	}
	return http.StatusBadGateway
}
