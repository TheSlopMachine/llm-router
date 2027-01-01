package luaplugin

import (
	"encoding/json"
	"time"
)

// Text is a dashboard string from a declaration: plain text shown as is, or
// a message key translated at render.
type Text struct {
	Plain     string         `json:"plain,omitempty"`
	Key       string         `json:"key,omitempty"`
	Variables map[string]any `json:"variables,omitempty"`
}

// Handler names of a provider declaration.
const (
	HandlerChat           = "chat"
	HandlerResponses      = "responses"
	HandlerEmbeddings     = "embeddings"
	HandlerImages         = "images"
	HandlerSpeech         = "speech"
	HandlerTranscriptions = "transcriptions"
	HandlerModerations    = "moderations"
	HandlerVideos         = "videos"
)

// RequestHandlers lists the request handler fields in contract order.
var RequestHandlers = []string{
	HandlerChat, HandlerResponses, HandlerEmbeddings, HandlerImages,
	HandlerSpeech, HandlerTranscriptions, HandlerModerations, HandlerVideos,
}

// Lifecycle hook names.
const (
	HookInstall   = "install"
	HookUpdate    = "update"
	HookUninstall = "uninstall"
	HookStart     = "start"
	HookStop      = "stop"
)

// LifecycleHooks lists every lifecycle hook.
var LifecycleHooks = []string{HookInstall, HookUpdate, HookUninstall, HookStart, HookStop}

// Billing kinds.
const (
	BillingMetered      = "metered"
	BillingPrepaid      = "prepaid"
	BillingFree         = "free"
	BillingSubscription = "subscription"
)

// CredentialMethod is one tab of the "Add credential" modal.
type CredentialMethod struct {
	ID     string `json:"id"`
	Label  Text   `json:"label"`
	View   string `json:"view"`
	Reauth bool   `json:"reauth,omitempty"`
}

// Who keeps the conversation state of the Responses API.
const (
	ResponsesStateRouter   = "router"
	ResponsesStateUpstream = "upstream"
)

// CredentialsDescriptor is the static part of a credentials declaration.
type CredentialsDescriptor struct {
	Methods     []CredentialMethod `json:"methods"`
	Validate    bool               `json:"validate,omitempty"`
	Refresh     bool               `json:"refresh,omitempty"`
	Label       bool               `json:"label,omitempty"`
	OnCreate    bool               `json:"on_create,omitempty"`
	OnUpdate    bool               `json:"on_update,omitempty"`
	OnDelete    bool               `json:"on_delete,omitempty"`
	Concurrency int                `json:"concurrency,omitempty"`
	// ConcurrencyFunction means the limit comes from a function of the
	// credential.
	ConcurrencyFunction bool          `json:"concurrency_function,omitempty"`
	Queue               time.Duration `json:"queue,omitempty"`
	Billing             string        `json:"billing"`
}

// SettingsDescriptor is the static part of a settings declaration.
type SettingsDescriptor struct {
	View     string                   `json:"view,omitempty"`
	Pages    []SettingsPageDescriptor `json:"pages,omitempty"`
	Defaults map[string]any           `json:"defaults"`
	Validate bool                     `json:"validate,omitempty"`
	OnChange bool                     `json:"on_change,omitempty"`
	// Secrets lists the setting keys bound to ui.secret in the view.
	Secrets []string `json:"secrets,omitempty"`
}

// SettingsPageDescriptor is one hash-routed page of a settings view.
type SettingsPageDescriptor struct {
	ID     string   `json:"id"`
	Title  Text     `json:"title"`
	View   string   `json:"view"`
	Params []string `json:"params,omitempty"`
}

// ProxyDescriptor is the proxy surface of a provider.
type ProxyDescriptor struct {
	Countries      []string `json:"countries"`
	DirectFallback bool     `json:"direct_fallback"`
	AutoPool       bool     `json:"auto_pool"`
	View           string   `json:"view,omitempty"`
}

// PageDescriptor is one provider page tab or plugin page.
type PageDescriptor struct {
	ID    string `json:"id"`
	Title Text   `json:"title"`
	Icon  string `json:"icon,omitempty"`
	View  string `json:"view"`
}

// MeterDescriptor is one declared meter.
type MeterDescriptor struct {
	Key         string   `json:"key"`
	Title       Text     `json:"title"`
	Description Text     `json:"description"`
	Unit        string   `json:"unit"`
	UnitTitle   Text     `json:"unit_title"`
	Scope       string   `json:"scope"`
	Groups      []string `json:"groups,omitempty"`
	Window      string   `json:"window"`
	Hidden      bool     `json:"hidden,omitempty"`
	Exhaust     string   `json:"exhaust"`
	Overage     *Overage `json:"overage,omitempty"`
}

// Overage is the price per unit beyond a meter's limit.
type Overage struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// JobDescriptor is one declared job.
type JobDescriptor struct {
	Every   time.Duration `json:"every"`
	OnStart bool          `json:"on_start,omitempty"`
	Timeout time.Duration `json:"timeout"`
}

// ProviderDescriptor is the static part of one plugin.provider call.
type ProviderDescriptor struct {
	Key                 string                     `json:"key"`
	Icon                string                     `json:"icon,omitempty"`
	Handlers            []string                   `json:"handlers"`
	Credentials         *CredentialsDescriptor     `json:"credentials,omitempty"`
	Settings            *SettingsDescriptor        `json:"settings,omitempty"`
	Proxy               *ProxyDescriptor           `json:"proxy,omitempty"`
	Pages               []PageDescriptor           `json:"pages,omitempty"`
	ModelsFunction      bool                       `json:"models_function,omitempty"`
	StaticModels        []json.RawMessage          `json:"static_models,omitempty"`
	ModelsPerCredential bool                       `json:"models_per_credential,omitempty"`
	ModelOverrides      map[string]json.RawMessage `json:"model_overrides,omitempty"`
	Meters              []MeterDescriptor          `json:"meters,omitempty"`
	TestCredential      bool                       `json:"test_credential,omitempty"`
	TestModel           bool                       `json:"test_model,omitempty"`
	TestCooldown        time.Duration              `json:"test_cooldown"`
	Jobs                map[string]JobDescriptor   `json:"jobs,omitempty"`
	Lifecycle           []string                   `json:"lifecycle,omitempty"`
	Billing             string                     `json:"billing,omitempty"`
	ResponsesState      string                     `json:"responses_state"`
	Media               string                     `json:"media,omitempty"`
}

// Serves reports whether the provider declares handler.
func (provider *ProviderDescriptor) Serves(handler string) bool {
	for _, name := range provider.Handlers {
		if name == handler {
			return true
		}
	}
	return false
}

// ServesText reports whether the provider serves chat or responses.
func (provider *ProviderDescriptor) ServesText() bool {
	return provider.Serves(HandlerChat) || provider.Serves(HandlerResponses)
}

// HasHook reports whether the provider declares a lifecycle hook.
func (provider *ProviderDescriptor) HasHook(hook string) bool {
	for _, name := range provider.Lifecycle {
		if name == hook {
			return true
		}
	}
	return false
}

// ProxySourceDescriptor is one plugin.proxy_source call.
type ProxySourceDescriptor struct {
	Key   string        `json:"key"`
	Icon  string        `json:"icon,omitempty"`
	Every time.Duration `json:"every"`
}

// MigrationDescriptor is one plugin.migrations step.
type MigrationDescriptor struct {
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Credentials bool   `json:"credentials,omitempty"`
	Settings    bool   `json:"settings,omitempty"`
	Storage     bool   `json:"storage,omitempty"`
	Run         bool   `json:"run,omitempty"`
}

// LibraryLock is one resolved library of a plugin.
type LibraryLock struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Source  string `json:"source"`
}

// Descriptor is everything a dry-run learns about a plugin. It is stored
// with the plugin and answers every question that needs no Lua call.
type Descriptor struct {
	Manifest        Manifest                          `json:"manifest"`
	ProviderKeys    []string                          `json:"provider_keys"`
	Providers       map[string]*ProviderDescriptor    `json:"providers"`
	ProxySourceKeys []string                          `json:"proxy_source_keys"`
	ProxySources    map[string]*ProxySourceDescriptor `json:"proxy_sources"`
	Locales         map[string]map[string]string      `json:"locales"`
	Pages           []PageDescriptor                  `json:"pages,omitempty"`
	Migrations      []MigrationDescriptor             `json:"migrations,omitempty"`
	Views           []string                          `json:"views,omitempty"`
	Lifecycle       []string                          `json:"lifecycle,omitempty"`
	Libraries       []LibraryLock                     `json:"libraries,omitempty"`
}

// HasPluginHook reports whether any provider declares a plugin-level hook.
func (descriptor *Descriptor) HasPluginHook(hook string) bool {
	for _, name := range descriptor.Lifecycle {
		if name == hook {
			return true
		}
	}
	return false
}
