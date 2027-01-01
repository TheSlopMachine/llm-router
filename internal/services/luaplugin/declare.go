package luaplugin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

var (
	jobNamePattern   = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	viewIDPattern    = regexp.MustCompile(`^[a-z0-9_.]{1,64}$`)
	meterKeyPattern  = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	countryPattern   = regexp.MustCompile(`^[A-Z]{2}$`)
	currencyPattern  = regexp.MustCompile(`^[A-Z]{3}$`)
	localeKeyMaximum = spec.LocaleKeyBytes
)

// Limits of declarations.
const (
	maxJobsPerProvider     = spec.JobsPerProvider
	maxMetersPerProvider   = spec.MetersPerProvider
	maxLocaleEntries       = spec.LocaleEntries
	maxLocaleValueBytes    = spec.LocaleValueBytes
	defaultTestCooldown    = 5 * time.Minute
	defaultJobTimeout      = time.Minute
	defaultProxySourceTick = time.Hour
)

// meterUnits are the non-currency meter units.
var meterUnits = []string{"requests", "tokens", "input_tokens", "output_tokens", "credits", "percent"}

// meterScopes are the meter scopes.
var meterScopes = []string{"provider", "credential", "model", "credential_model", "group", "exit"}

// providerFunctions are the Lua functions of one provider in one state.
type providerFunctions struct {
	handlers       map[string]*lua.LFunction
	videos         map[string]*lua.LFunction
	models         *lua.LFunction
	testCredential *lua.LFunction
	testModel      *lua.LFunction
	validate       *lua.LFunction
	refresh        *lua.LFunction
	label          *lua.LFunction
	onCreate       *lua.LFunction
	onUpdate       *lua.LFunction
	onDelete       *lua.LFunction
	concurrency    *lua.LFunction
	settingsCheck  *lua.LFunction
	settingsChange *lua.LFunction
	jobs           map[string]*lua.LFunction
	lifecycle      map[string]*lua.LFunction
}

type providerDeclaration struct {
	descriptor *ProviderDescriptor
	functions  *providerFunctions
}

type proxySourceDeclaration struct {
	descriptor *ProxySourceDescriptor
	fetch      *lua.LFunction
}

type migrationDeclaration struct {
	descriptor  MigrationDescriptor
	credentials *lua.LFunction
	settings    *lua.LFunction
	storage     *lua.LFunction
	run         *lua.LFunction
}

type libraryDeclaration struct {
	id           string
	manifestSeen bool
	manifest     *Manifest
}

// declarations are what the top level of a plugin declared in one state.
type declarations struct {
	manifestSeen     bool
	manifest         *Manifest
	providers        map[string]*providerDeclaration
	providerOrder    []string
	proxySources     map[string]*proxySourceDeclaration
	proxySourceOrder []string
	views            map[string]*viewDefinition
	viewOrder        []string
	pages            []PageDescriptor
	migrations       []*migrationDeclaration
	locales          map[string]map[string]string
	libraryLocales   map[string]map[string]string
	usedKeys         map[string]bool
	currentLibrary   *libraryDeclaration
}

func newDeclarations() *declarations {
	return &declarations{
		providers:      map[string]*providerDeclaration{},
		proxySources:   map[string]*proxySourceDeclaration{},
		views:          map[string]*viewDefinition{},
		locales:        map[string]map[string]string{},
		libraryLocales: map[string]map[string]string{},
		usedKeys:       map[string]bool{},
	}
}

// descriptor builds the static description of the declarations.
func (d *declarations) descriptor() *Descriptor {
	descriptor := &Descriptor{
		Manifest:        *d.manifest,
		ProviderKeys:    append([]string{}, d.providerOrder...),
		Providers:       map[string]*ProviderDescriptor{},
		ProxySourceKeys: append([]string{}, d.proxySourceOrder...),
		ProxySources:    map[string]*ProxySourceDescriptor{},
		Locales:         d.mergedLocales(),
		Pages:           d.pages,
		Views:           append([]string{}, d.viewOrder...),
	}
	hooks := map[string]bool{}
	for _, key := range d.providerOrder {
		provider := d.providers[key].descriptor
		descriptor.Providers[key] = provider
		for _, hook := range []string{HookInstall, HookUpdate, HookUninstall} {
			if provider.HasHook(hook) {
				hooks[hook] = true
			}
		}
	}
	for _, hook := range []string{HookInstall, HookUpdate, HookUninstall} {
		if hooks[hook] {
			descriptor.Lifecycle = append(descriptor.Lifecycle, hook)
		}
	}
	for _, key := range d.proxySourceOrder {
		descriptor.ProxySources[key] = d.proxySources[key].descriptor
	}
	for _, migration := range d.migrations {
		descriptor.Migrations = append(descriptor.Migrations, migration.descriptor)
	}
	return descriptor
}

// mergedLocales lays plugin locales over library locales.
func (d *declarations) mergedLocales() map[string]map[string]string {
	merged := map[string]map[string]string{}
	for _, source := range []map[string]map[string]string{d.libraryLocales, d.locales} {
		for locale, entries := range source {
			if merged[locale] == nil {
				merged[locale] = map[string]string{}
			}
			for key, value := range entries {
				merged[locale][key] = value
			}
		}
	}
	return merged
}

// finish runs the checks that need every declaration.
func (d *declarations) finish(sb *sandbox) error {
	for _, key := range d.providerOrder {
		provider := d.providers[key].descriptor
		views := []string{}
		if provider.Credentials != nil {
			for _, method := range provider.Credentials.Methods {
				views = append(views, method.View)
			}
		}
		if provider.Settings != nil {
			if provider.Settings.View != "" {
				views = append(views, provider.Settings.View)
				provider.Settings.Secrets = append(provider.Settings.Secrets, d.secretBindings(provider.Settings.View)...)
			}
			for _, page := range provider.Settings.Pages {
				views = append(views, page.View)
				for _, secret := range d.secretBindings(page.View) {
					if !slices.Contains(provider.Settings.Secrets, secret) {
						provider.Settings.Secrets = append(provider.Settings.Secrets, secret)
					}
				}
			}
		}
		if provider.Proxy != nil && provider.Proxy.View != "" {
			views = append(views, provider.Proxy.View)
		}
		for _, page := range provider.Pages {
			views = append(views, page.View)
		}
		for _, view := range views {
			if _, ok := d.views[view]; !ok {
				return fmt.Errorf("provider %q names view %q, which no ui.view declares", key, view)
			}
		}
	}
	for _, page := range d.pages {
		if _, ok := d.views[page.View]; !ok {
			return fmt.Errorf("plugin page %q names view %q, which no ui.view declares", page.ID, page.View)
		}
	}
	if sb.mode != loadDryRun {
		return nil
	}
	english := d.mergedLocales()["en"]
	missing := []string{}
	for key := range d.usedKeys {
		if _, ok := english[key]; !ok && !knownRouterKey(key) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("ui.t key %q is missing from the en locale", missing[0])
	}
	return nil
}

// secretBindings lists the paths bound to ui.secret in a settings view's
// static tree, as far as the view declares them in its definition.
func (d *declarations) secretBindings(viewID string) []string {
	view := d.views[viewID]
	if view == nil {
		return nil
	}
	return append([]string{}, view.secrets...)
}

func (sb *sandbox) requireManifest(L *lua.LState, caller string) {
	if !sb.declared.manifestSeen {
		L.RaiseError("%s: plugin.manifest must run first", caller)
	}
}

func (sb *sandbox) openPlugin() lua.LValue {
	L := sb.L
	module := L.NewTable()
	d := sb.declared
	set := func(name string, function lua.LGFunction) {
		module.RawSetString(name, L.NewFunction(function))
	}
	set("manifest", func(L *lua.LState) int {
		if d.manifestSeen {
			L.RaiseError("plugin.manifest: runs once")
		}
		if d.currentLibrary != nil {
			L.RaiseError("plugin.manifest: a library uses library.manifest")
		}
		d.manifest = readManifest(L, L.Get(1), false, sb.mode == loadManifest)
		d.manifestSeen = true
		if sb.mode == loadManifest {
			panic(&lua.ApiError{Type: lua.ApiErrorRun, Object: lua.LString(errManifestRead.Error()), Cause: errManifestRead})
		}
		if err := CheckAPI(d.manifest.API); err != nil {
			L.RaiseError("plugin.manifest: %s", err.Error())
		}
		return 0
	})
	set("provider", func(L *lua.LState) int {
		sb.requireManifest(L, "plugin.provider")
		key := L.CheckString(1)
		if !declarationKeyPattern.MatchString(key) {
			L.RaiseError("plugin.provider: key %q must match %s", key, declarationKeyPattern.String())
		}
		if models.BuiltinProviderType(key) {
			L.RaiseError("plugin.provider: key %q is reserved by the router", key)
		}
		if _, exists := d.providers[key]; exists {
			L.RaiseError("plugin.provider: key %q is declared twice", key)
		}
		if _, exists := d.proxySources[key]; exists {
			L.RaiseError("plugin.provider: key %q is already a proxy source", key)
		}
		d.providers[key] = sb.readProvider(L, key, L.Get(2))
		d.providerOrder = append(d.providerOrder, key)
		return 0
	})
	set("proxy_source", func(L *lua.LState) int {
		sb.requireManifest(L, "plugin.proxy_source")
		key := L.CheckString(1)
		if !declarationKeyPattern.MatchString(key) {
			L.RaiseError("plugin.proxy_source: key %q must match %s", key, declarationKeyPattern.String())
		}
		if _, exists := d.providers[key]; exists {
			L.RaiseError("plugin.proxy_source: key %q is already a provider", key)
		}
		if _, exists := d.proxySources[key]; exists {
			L.RaiseError("plugin.proxy_source: key %q is declared twice", key)
		}
		caller := "plugin.proxy_source(" + key + ")"
		options := luavalue.CheckOptions(L, L.Get(2), caller, spec.ProxySource.Names()...)
		fetch := options.Function("fetch")
		if fetch == nil {
			options.Fail("fetch", "is required")
		}
		descriptor := &ProxySourceDescriptor{
			Key:   key,
			Icon:  options.String("icon", ""),
			Every: options.Duration("every", defaultProxySourceTick, 5*time.Minute, 24*time.Hour),
		}
		if descriptor.Icon != "" {
			if err := validateIcon(descriptor.Icon); err != nil {
				options.Fail("icon", "%s", err.Error())
			}
		}
		d.proxySources[key] = &proxySourceDeclaration{descriptor: descriptor, fetch: fetch}
		d.proxySourceOrder = append(d.proxySourceOrder, key)
		return 0
	})
	set("locales", func(L *lua.LState) int {
		sb.requireManifest(L, "plugin.locales")
		readLocales(L, L.Get(1), "plugin.locales", "", d.locales)
		return 0
	})
	set("page", func(L *lua.LState) int {
		sb.requireManifest(L, "plugin.page")
		id := L.CheckString(1)
		if !declarationKeyPattern.MatchString(id) {
			L.RaiseError("plugin.page: id %q must match %s", id, declarationKeyPattern.String())
		}
		for _, page := range d.pages {
			if page.ID == id {
				L.RaiseError("plugin.page: id %q is declared twice", id)
			}
		}
		d.pages = append(d.pages, sb.readPage(L, L.Get(2), "plugin.page("+id+")", id))
		return 0
	})
	set("migrations", func(L *lua.LState) int {
		sb.requireManifest(L, "plugin.migrations")
		if len(d.migrations) > 0 {
			L.RaiseError("plugin.migrations: runs once")
		}
		steps := L.CheckTable(1)
		previous := SemVer{}
		own, _ := ParseSemVer(d.manifest.Version)
		for i := 1; i <= steps.Len(); i++ {
			caller := fmt.Sprintf("plugin.migrations[%d]", i)
			options := luavalue.CheckOptions(L, steps.RawGetInt(i), caller, spec.Migration.Names()...)
			version, err := ParseSemVer(options.String("version", ""))
			if err != nil {
				options.Fail("version", "%s", err.Error())
			}
			if i > 1 && version.Compare(previous) <= 0 {
				options.Fail("version", "must be greater than the step before, got %s after %s", version, previous)
			}
			if version.Compare(own) > 0 {
				options.Fail("version", "%s is above the plugin version %s", version, own)
			}
			previous = version
			step := &migrationDeclaration{
				descriptor:  MigrationDescriptor{Version: version.String(), Description: options.String("description", "")},
				credentials: options.Function("credentials"),
				settings:    options.Function("settings"),
				storage:     options.Function("storage"),
				run:         options.Function("run"),
			}
			step.descriptor.Credentials = step.credentials != nil
			step.descriptor.Settings = step.settings != nil
			step.descriptor.Storage = step.storage != nil
			step.descriptor.Run = step.run != nil
			if !step.descriptor.Credentials && !step.descriptor.Settings && !step.descriptor.Storage && !step.descriptor.Run {
				L.RaiseError("%s: a step needs credentials, settings, storage or run", caller)
			}
			d.migrations = append(d.migrations, step)
		}
		return 0
	})
	return module
}

func (sb *sandbox) openLibraryModule() lua.LValue {
	L := sb.L
	module := L.NewTable()
	d := sb.declared
	module.RawSetString("manifest", L.NewFunction(func(L *lua.LState) int {
		library := d.currentLibrary
		if library == nil {
			L.RaiseError("library.manifest: only a library file calls it")
		}
		if library.manifestSeen {
			L.RaiseError("library.manifest: runs once")
		}
		manifest := readManifest(L, L.Get(1), true, sb.mode == loadManifest)
		if library.id != "" && manifest.ID != library.id {
			L.RaiseError("library.manifest: id %q does not match the required id %q", manifest.ID, library.id)
		}
		if err := CheckAPI(manifest.API); err != nil {
			L.RaiseError("library.manifest: %s", err.Error())
		}
		library.manifest = manifest
		library.manifestSeen = true
		if sb.mode == loadManifest && d.manifest == nil {
			panic(&lua.ApiError{Type: lua.ApiErrorRun, Object: lua.LString(errManifestRead.Error()), Cause: errManifestRead})
		}
		return 0
	}))
	module.RawSetString("locales", L.NewFunction(func(L *lua.LState) int {
		library := d.currentLibrary
		if library == nil {
			L.RaiseError("library.locales: only a library file calls it")
		}
		_, name, _ := strings.Cut(library.id, "/")
		readLocales(L, L.Get(1), "library.locales", name+".", d.libraryLocales)
		return 0
	}))
	return module
}

func readLocales(L *lua.LState, value lua.LValue, caller, prefix string, target map[string]map[string]string) {
	table, ok := value.(*lua.LTable)
	if !ok {
		L.RaiseError("%s: expected a table of locale code to entries", caller)
	}
	table.ForEach(func(code, entries lua.LValue) {
		locale, ok := code.(lua.LString)
		if !ok || len(locale) < 2 || len(locale) > 16 {
			L.RaiseError("%s: locale codes must be strings like \"en\", got %q", caller, code.String())
		}
		entryTable, ok := entries.(*lua.LTable)
		if !ok {
			L.RaiseError("%s: entries of %q must be a table", caller, string(locale))
		}
		if target[string(locale)] == nil {
			target[string(locale)] = map[string]string{}
		}
		count := 0
		entryTable.ForEach(func(key, text lua.LValue) {
			name, ok := key.(lua.LString)
			if !ok || len(name) == 0 || len(name) > localeKeyMaximum {
				L.RaiseError("%s: %s keys must be 1 to %d bytes", caller, string(locale), localeKeyMaximum)
			}
			if prefix != "" && !strings.HasPrefix(string(name), prefix) {
				L.RaiseError("%s: key %q must start with %q", caller, string(name), prefix)
			}
			value, ok := text.(lua.LString)
			if !ok || len(value) == 0 || len(value) > maxLocaleValueBytes {
				L.RaiseError("%s: value of %q must be 1 to %d bytes", caller, string(name), maxLocaleValueBytes)
			}
			target[string(locale)][string(name)] = string(value)
			count++
		})
		if len(target[string(locale)]) > maxLocaleEntries {
			L.RaiseError("%s: %s holds more than %d entries", caller, string(locale), maxLocaleEntries)
		}
	})
	if prefix == "" {
		if _, ok := target["en"]; !ok {
			L.RaiseError("%s: the en locale is required", caller)
		}
	}
}

func (sb *sandbox) readPage(L *lua.LState, value lua.LValue, caller, id string) PageDescriptor {
	options := luavalue.CheckOptions(L, value, caller, spec.Page.Names()...)
	page := PageDescriptor{ID: id, Icon: options.String("icon", "")}
	if options.Has("id") {
		page.ID = options.String("id", "")
	}
	if !declarationKeyPattern.MatchString(page.ID) {
		options.Fail("id", "must match %s", declarationKeyPattern.String())
	}
	page.Title = sb.readText(L, options.Get("title"), caller+": title", true)
	page.View = sb.viewReference(L, options.Get("view"), caller+": view")
	return page
}

func (sb *sandbox) readProvider(L *lua.LState, key string, value lua.LValue) *providerDeclaration {
	caller := "plugin.provider(" + key + ")"
	options := luavalue.CheckOptions(L, value, caller, spec.Provider.Names()...)
	descriptor := &ProviderDescriptor{Key: key, Icon: options.String("icon", ""), ResponsesState: "router"}
	functions := &providerFunctions{
		handlers:  map[string]*lua.LFunction{},
		videos:    map[string]*lua.LFunction{},
		jobs:      map[string]*lua.LFunction{},
		lifecycle: map[string]*lua.LFunction{},
	}
	if descriptor.Icon != "" {
		if err := validateIcon(descriptor.Icon); err != nil {
			options.Fail("icon", "%s", err.Error())
		}
	}
	for _, handler := range RequestHandlers {
		if handler == HandlerVideos {
			continue
		}
		if function := options.Function(handler); function != nil {
			functions.handlers[handler] = function
			descriptor.Handlers = append(descriptor.Handlers, handler)
		}
	}
	if videos := options.Get(HandlerVideos); videos != lua.LNil {
		videoOptions := luavalue.CheckOptions(L, videos, caller+": videos", spec.Videos.Names()...)
		for _, name := range spec.Videos.Names() {
			function := videoOptions.Function(name)
			if function == nil {
				videoOptions.Fail(name, "is required")
			}
			functions.videos[name] = function
		}
		descriptor.Handlers = append(descriptor.Handlers, HandlerVideos)
	}
	if len(descriptor.Handlers) == 0 {
		L.RaiseError("%s: a provider must serve at least one handler", caller)
	}
	if credentials := options.Get("credentials"); credentials != lua.LNil {
		descriptor.Credentials = sb.readCredentials(L, credentials, caller+": credentials", functions)
	}
	if settings := options.Get("settings"); settings != lua.LNil {
		descriptor.Settings = sb.readSettings(L, settings, caller+": settings", functions)
	}
	if proxy := options.Get("proxy"); proxy != lua.LNil {
		proxyOptions := luavalue.CheckOptions(L, proxy, caller+": proxy", spec.ProxySurface.Names()...)
		surface := &ProxyDescriptor{
			Countries:      proxyOptions.StringList("countries"),
			DirectFallback: proxyOptions.Bool("direct_fallback", true),
			AutoPool:       proxyOptions.Bool("auto_pool", true),
		}
		for _, country := range surface.Countries {
			if !countryPattern.MatchString(country) {
				proxyOptions.Fail("countries", "has an invalid country code %q", country)
			}
		}
		if surface.Countries == nil {
			surface.Countries = []string{}
		}
		if view := proxyOptions.Get("view"); view != lua.LNil {
			surface.View = sb.viewReference(L, view, caller+": proxy.view")
		}
		descriptor.Proxy = surface
	}
	if pages := options.TableField("pages"); pages != nil {
		for i := 1; i <= pages.Len(); i++ {
			page := sb.readPage(L, pages.RawGetInt(i), fmt.Sprintf("%s: pages[%d]", caller, i), "")
			for _, existing := range descriptor.Pages {
				if existing.ID == page.ID {
					L.RaiseError("%s: page %q is declared twice", caller, page.ID)
				}
			}
			descriptor.Pages = append(descriptor.Pages, page)
		}
	}
	switch catalog := options.Get("models").(type) {
	case *lua.LNilType:
	case *lua.LFunction:
		functions.models = catalog
		descriptor.ModelsFunction = true
	case *lua.LTable:
		names := map[string]bool{}
		for i := 1; i <= catalog.Len(); i++ {
			card := readCard(L, catalog.RawGetInt(i), fmt.Sprintf("%s: models[%d]", caller, i), false)
			if names[card.Name] {
				L.RaiseError("%s: model %q is listed twice", caller, card.Name)
			}
			names[card.Name] = true
			encoded, _ := json.Marshal(card)
			descriptor.StaticModels = append(descriptor.StaticModels, encoded)
		}
	default:
		options.Fail("models", "must be a function or an array of cards")
	}
	descriptor.ModelsPerCredential = options.Bool("models_per_credential", false)
	if descriptor.ModelsPerCredential && (descriptor.Credentials == nil || !descriptor.ModelsFunction) {
		options.Fail("models_per_credential", "needs credentials and a models function")
	}
	if overrides := options.TableField("model_overrides"); overrides != nil {
		descriptor.ModelOverrides = map[string]json.RawMessage{}
		overrides.ForEach(func(name, card lua.LValue) {
			modelName, ok := name.(lua.LString)
			if !ok || modelName == "" {
				options.Fail("model_overrides", "keys must be model names")
			}
			override := readCard(L, card, caller+": model_overrides."+string(modelName), true)
			encoded, _ := json.Marshal(override)
			descriptor.ModelOverrides[string(modelName)] = encoded
		})
	}
	if meters := options.TableField("meters"); meters != nil {
		descriptor.Meters = sb.readMeters(L, meters, caller+": meters")
	}
	functions.testCredential = options.Function("test_credential")
	functions.testModel = options.Function("test_model")
	descriptor.TestCredential = functions.testCredential != nil
	descriptor.TestModel = functions.testModel != nil
	descriptor.TestCooldown = options.Duration("test_cooldown", defaultTestCooldown, time.Minute, 24*time.Hour)
	if jobs := options.TableField("jobs"); jobs != nil {
		descriptor.Jobs = map[string]JobDescriptor{}
		jobs.ForEach(func(name, job lua.LValue) {
			jobName, ok := name.(lua.LString)
			if !ok || !jobNamePattern.MatchString(string(jobName)) {
				options.Fail("jobs", "names must match %s, got %q", jobNamePattern.String(), name.String())
			}
			jobOptions := luavalue.CheckOptions(L, job, caller+": jobs."+string(jobName), spec.Job.Names()...)
			if !jobOptions.Has("every") {
				jobOptions.Fail("every", "is required")
			}
			run := jobOptions.Function("run")
			if run == nil {
				jobOptions.Fail("run", "is required")
			}
			descriptor.Jobs[string(jobName)] = JobDescriptor{
				Every:   jobOptions.Duration("every", 0, spec.JobIntervalMinimum, spec.JobIntervalMaximum),
				OnStart: jobOptions.Bool("on_start", false),
				Timeout: jobOptions.Duration("timeout", defaultJobTimeout, time.Second, 15*time.Minute),
			}
			functions.jobs[string(jobName)] = run
		})
		if len(descriptor.Jobs) > maxJobsPerProvider {
			options.Fail("jobs", "may hold at most %d jobs", maxJobsPerProvider)
		}
	}
	if lifecycle := options.Get("lifecycle"); lifecycle != lua.LNil {
		hookOptions := luavalue.CheckOptions(L, lifecycle, caller+": lifecycle", spec.Lifecycle.Names()...)
		for _, hook := range LifecycleHooks {
			if function := hookOptions.Function(hook); function != nil {
				functions.lifecycle[hook] = function
				descriptor.Lifecycle = append(descriptor.Lifecycle, hook)
			}
		}
	}
	descriptor.Billing = options.String("billing", "")
	if descriptor.Billing != "" && !slices.Contains([]string{BillingMetered, BillingPrepaid, BillingFree, BillingSubscription}, descriptor.Billing) {
		options.Fail("billing", "must be metered, prepaid, free or subscription")
	}
	if descriptor.Billing != "" && descriptor.Credentials != nil {
		options.Fail("billing", "is for keyless providers: set credentials.billing instead")
	}
	descriptor.ResponsesState = options.String("responses_state", ResponsesStateRouter)
	if descriptor.ResponsesState != ResponsesStateRouter && descriptor.ResponsesState != ResponsesStateUpstream {
		options.Fail("responses_state", "must be \"router\" or \"upstream\"")
	}
	if descriptor.ResponsesState == ResponsesStateUpstream && !descriptor.Serves(HandlerResponses) {
		options.Fail("responses_state", "\"upstream\" needs a responses handler")
	}
	descriptor.Media = options.String("media", "inline")
	if descriptor.Media != "inline" && descriptor.Media != "handles" {
		options.Fail("media", "must be \"inline\" or \"handles\"")
	}
	return &providerDeclaration{descriptor: descriptor, functions: functions}
}

func (sb *sandbox) readCredentials(L *lua.LState, value lua.LValue, caller string, functions *providerFunctions) *CredentialsDescriptor {
	table, ok := value.(*lua.LTable)
	if !ok {
		L.RaiseError("%s: expected a table", caller)
	}
	descriptor := &CredentialsDescriptor{Billing: BillingMetered}
	allowed := spec.Credentials.Names()
	hash := L.NewTable()
	table.ForEach(func(key, item lua.LValue) {
		if _, ok := key.(lua.LNumber); ok {
			return
		}
		name, ok := key.(lua.LString)
		if !ok || !slices.Contains(allowed, string(name)) {
			L.RaiseError("%s: unknown option %q", caller, key.String())
		}
		hash.RawSetString(string(name), item)
	})
	for i := 1; i <= table.Len(); i++ {
		method := sb.readMethod(L, table.RawGetInt(i), fmt.Sprintf("%s[%d]", caller, i))
		for _, existing := range descriptor.Methods {
			if existing.ID == method.ID {
				L.RaiseError("%s: method %q is declared twice", caller, method.ID)
			}
		}
		descriptor.Methods = append(descriptor.Methods, method)
	}
	if len(descriptor.Methods) == 0 {
		L.RaiseError("%s: list at least one credential method", caller)
	}
	options := &luavalue.Options{L: L, Table: hash}
	functions.validate = optionalFunction(L, options, caller, "validate")
	functions.refresh = optionalFunction(L, options, caller, "refresh")
	functions.label = optionalFunction(L, options, caller, "label")
	functions.onCreate = optionalFunction(L, options, caller, "on_create")
	functions.onUpdate = optionalFunction(L, options, caller, "on_update")
	functions.onDelete = optionalFunction(L, options, caller, "on_delete")
	descriptor.Validate = functions.validate != nil
	descriptor.Refresh = functions.refresh != nil
	descriptor.Label = functions.label != nil
	descriptor.OnCreate = functions.onCreate != nil
	descriptor.OnUpdate = functions.onUpdate != nil
	descriptor.OnDelete = functions.onDelete != nil
	switch concurrency := hash.RawGetString("concurrency").(type) {
	case *lua.LNilType:
	case lua.LNumber:
		if concurrency < 1 || concurrency > 1024 || float64(concurrency) != float64(int(concurrency)) {
			L.RaiseError("%s: concurrency must be a whole number from 1 to 1024", caller)
		}
		descriptor.Concurrency = int(concurrency)
	case *lua.LFunction:
		functions.concurrency = concurrency
		descriptor.ConcurrencyFunction = true
	default:
		L.RaiseError("%s: concurrency must be a number or a function", caller)
	}
	if queue := hash.RawGetString("queue"); queue != lua.LNil {
		wait, err := luavalue.DurationValue(queue)
		if err != nil || wait > 10*time.Minute {
			L.RaiseError("%s: queue must be a duration up to 10m", caller)
		}
		descriptor.Queue = wait
	}
	if billing, ok := hash.RawGetString("billing").(lua.LString); ok {
		descriptor.Billing = string(billing)
	} else if hash.RawGetString("billing") != lua.LNil {
		L.RaiseError("%s: billing must be a string", caller)
	}
	if !slices.Contains([]string{BillingMetered, BillingPrepaid, BillingFree, BillingSubscription}, descriptor.Billing) {
		L.RaiseError("%s: billing must be metered, prepaid, free or subscription", caller)
	}
	return descriptor
}

func optionalFunction(L *lua.LState, options *luavalue.Options, caller, field string) *lua.LFunction {
	switch value := options.Get(field).(type) {
	case *lua.LNilType:
		return nil
	case *lua.LFunction:
		return value
	default:
		L.RaiseError("%s: %s must be a function, got a %s", caller, field, value.Type().String())
		return nil
	}
}

func (sb *sandbox) readMethod(L *lua.LState, value lua.LValue, caller string) CredentialMethod {
	options := luavalue.CheckOptions(L, value, caller, spec.CredentialMethod.Names()...)
	method := CredentialMethod{ID: options.String("id", ""), Reauth: options.Bool("reauth", false)}
	if !declarationKeyPattern.MatchString(method.ID) {
		options.Fail("id", "must match %s", declarationKeyPattern.String())
	}
	method.Label = sb.readText(L, options.Get("label"), caller+": label", true)
	method.View = sb.viewReference(L, options.Get("view"), caller+": view")
	return method
}

func (sb *sandbox) readSettings(L *lua.LState, value lua.LValue, caller string, functions *providerFunctions) *SettingsDescriptor {
	options := luavalue.CheckOptions(L, value, caller, spec.Settings.Names()...)
	descriptor := &SettingsDescriptor{Defaults: map[string]any{}}
	if view := options.Get("view"); view != lua.LNil {
		descriptor.View = sb.viewReference(L, view, caller+": view")
	}
	if defaults := options.Get("defaults"); defaults != lua.LNil {
		converted, err := luavalue.ToMap(defaults)
		if err != nil {
			options.Fail("defaults", "%s", err.Error())
		}
		descriptor.Defaults = converted
	}
	functions.settingsCheck = options.Function("validate")
	functions.settingsChange = options.Function("on_change")
	descriptor.Validate = functions.settingsCheck != nil
	descriptor.OnChange = functions.settingsChange != nil
	if pages := options.TableField("pages"); pages != nil {
		for i := 1; i <= pages.Len(); i++ {
			page := sb.readSettingsPage(L, pages.RawGetInt(i), fmt.Sprintf("%s: pages[%d]", caller, i))
			for _, existing := range descriptor.Pages {
				if existing.ID == page.ID {
					L.RaiseError("%s: page %q is declared twice", caller, page.ID)
				}
			}
			descriptor.Pages = append(descriptor.Pages, page)
		}
	}
	return descriptor
}

func (sb *sandbox) readSettingsPage(L *lua.LState, value lua.LValue, caller string) SettingsPageDescriptor {
	options := luavalue.CheckOptions(L, value, caller, spec.SettingsPage.Names()...)
	page := SettingsPageDescriptor{ID: options.String("id", "")}
	if !declarationKeyPattern.MatchString(page.ID) {
		options.Fail("id", "must match %s", declarationKeyPattern.String())
	}
	page.Title = sb.readText(L, options.Get("title"), caller+": title", true)
	page.View = sb.viewReference(L, options.Get("view"), caller+": view")
	page.Params = options.StringList("params")
	seen := map[string]bool{}
	for _, name := range page.Params {
		if !declarationKeyPattern.MatchString(name) {
			options.Fail("params", "name %q must match %s", name, declarationKeyPattern.String())
		}
		if name == "provider" || name == "settings" || name == "page" || name == "credential" {
			options.Fail("params", "name %q is reserved", name)
		}
		if seen[name] {
			options.Fail("params", "name %q is declared twice", name)
		}
		seen[name] = true
	}
	return page
}

func (sb *sandbox) readMeters(L *lua.LState, table *lua.LTable, caller string) []MeterDescriptor {
	var meters []MeterDescriptor
	table.ForEach(func(key, value lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok || !meterKeyPattern.MatchString(string(name)) {
			L.RaiseError("%s: keys must match %s, got %q", caller, meterKeyPattern.String(), key.String())
		}
		label := caller + "." + string(name)
		options := luavalue.CheckOptions(L, value, label, spec.Meter.Names()...)
		meter := MeterDescriptor{
			Key:         string(name),
			Title:       sb.readText(L, options.Get("title"), label+": title", true),
			Description: sb.readText(L, options.Get("description"), label+": description", false),
			UnitTitle:   sb.readText(L, options.Get("unit_title"), label+": unit_title", false),
			Unit:        options.String("unit", ""),
			Scope:       options.String("scope", ""),
			Groups:      options.StringList("groups"),
			Window:      options.String("window", ""),
			Hidden:      options.Bool("hidden", false),
			Exhaust:     options.String("exhaust", "skip"),
		}
		if !slices.Contains(meterUnits, meter.Unit) && !currencyPattern.MatchString(meter.Unit) {
			options.Fail("unit", "must be one of %s or a currency code", strings.Join(meterUnits, ", "))
		}
		if !slices.Contains(meterScopes, meter.Scope) {
			options.Fail("scope", "must be one of %s", strings.Join(meterScopes, ", "))
		}
		if len(meter.Groups) > 0 && meter.Scope != "group" {
			options.Fail("groups", "requires scope \"group\"")
		}
		if _, err := ParseMeterWindow(meter.Window); err != nil {
			options.Fail("window", "%s", err.Error())
		}
		if meter.Exhaust != "skip" && meter.Exhaust != "report" {
			options.Fail("exhaust", "must be \"skip\" or \"report\"")
		}
		if overage := options.Get("overage"); overage != lua.LNil {
			overageOptions := luavalue.CheckOptions(L, overage, label+": overage", spec.Overage.Names()...)
			meter.Overage = &Overage{
				Amount:   overageOptions.Number("amount", 0, 0, 1e9),
				Currency: strings.ToUpper(overageOptions.String("currency", "USD")),
			}
			if !currencyPattern.MatchString(meter.Overage.Currency) {
				overageOptions.Fail("currency", "must be an ISO 4217 code")
			}
		}
		meters = append(meters, meter)
	})
	if len(meters) > maxMetersPerProvider {
		L.RaiseError("%s: at most %d meters", caller, maxMetersPerProvider)
	}
	sort.Slice(meters, func(i, j int) bool { return meters[i].Key < meters[j].Key })
	return meters
}

// MeterWindow is a parsed meter window.
type MeterWindow struct {
	// Kind is "none", "rolling" or "calendar".
	Kind     string
	Duration time.Duration
	// Calendar is "day", "week" or "month" for calendar windows.
	Calendar string
}

// ParseMeterWindow reads a meter window.
func ParseMeterWindow(text string) (MeterWindow, error) {
	switch text {
	case "none":
		return MeterWindow{Kind: "none"}, nil
	case "day", "week", "month":
		return MeterWindow{Kind: "calendar", Calendar: text}, nil
	case "":
		return MeterWindow{}, fmt.Errorf("is required")
	}
	duration, err := luavalue.ParseDuration(text)
	if err != nil || duration < time.Second {
		return MeterWindow{}, fmt.Errorf("must be none, day, week, month or a duration, got %q", text)
	}
	return MeterWindow{Kind: "rolling", Duration: duration}, nil
}
