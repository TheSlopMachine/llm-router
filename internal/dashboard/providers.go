package dashboard

import (
	"context"
	"errors"
	"net/http"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

type providerView struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	TypeKey        string         `json:"type_key"`
	Type           string         `json:"type"`
	Qualifier      string         `json:"qualifier"`
	Config         map[string]any `json:"config"`
	BaseURL        string         `json:"base_url"`
	IconURL        string         `json:"icon_url"`
	IsUIReadonly   bool           `json:"is_ui_readonly"`
	IsUIHidden     bool           `json:"is_ui_hidden"`
	Disabled       bool           `json:"disabled"`
	DisabledBy     string         `json:"disabled_by,omitempty"`
	DisabledReason string         `json:"disabled_reason,omitempty"`
	DisabledAt     *time.Time     `json:"disabled_at,omitempty"`
	// NetworkNodes counts the network peers that offer this provider id.
	NetworkNodes int `json:"network_nodes"`
	// Status is the status line the plugin set for the provider.
	Status *statusView `json:"status,omitempty"`
	// Migrating is set while data migrations run or after one failed.
	Migrating        bool   `json:"migrating,omitempty"`
	MigrationFailure string `json:"migration_failure,omitempty"`
}

// providerView renders a provider with its plugin status and the count of
// peers that offer it.
func (h *Handler) providerView(r *http.Request, instance *models.ProviderInstance) providerView {
	view := toProviderView(instance, h.gormProviderService)
	view.Status = h.pluginStatus(instance.TypeKey, instance.StatusJSON, requestLocale(r))
	if h.networkService != nil {
		view.NetworkNodes = h.networkService.NodesOffering(instance.ID)
	}
	return view
}

func toProviderView(provider *models.ProviderInstance, providerService *provider.GormService) providerView {
	config := provider.Config
	if config == nil {
		config = map[string]any{}
	}
	baseURL, _ := config["base_url"].(string)
	return providerView{
		ID: provider.ID, Name: provider.Name, TypeKey: provider.TypeKey, Type: provider.TypeKey,
		Qualifier: provider.Qualifier, Config: config, BaseURL: baseURL, IconURL: providerService.Icon(provider),
		IsUIReadonly: provider.IsUIReadonly, IsUIHidden: provider.IsUIHidden,
		Disabled: provider.Disabled, DisabledBy: provider.DisabledBy, DisabledReason: provider.DisabledReason,
		DisabledAt: provider.DisabledAt, Migrating: provider.Migrating, MigrationFailure: provider.MigrationFailure,
	}
}

// visibleProviders drops UI-hidden rows and rows whose plugin is disabled.
// Router, models and metrics keep using the full service-level list.
func (h *Handler) visibleProviders(all []*models.ProviderInstance) []*models.ProviderInstance {
	out := make([]*models.ProviderInstance, 0, len(all))
	for _, provider := range all {
		if provider.IsUIHidden || !h.gormProviderService.IsTypeAvailable(provider.TypeKey) {
			continue
		}
		out = append(out, provider)
	}
	return out
}

// loadVisibleProvider resolves a provider for UI management endpoints.
// Hidden rows and rows with a disabled plugin behave as nonexistent.
func (h *Handler) loadVisibleProvider(ctx context.Context, id string) (*models.ProviderInstance, bool) {
	provider, err := h.gormProviderService.Get(ctx, id)
	if err != nil || provider.IsUIHidden || !h.gormProviderService.IsTypeAvailable(provider.TypeKey) {
		h.logDebug("Provider not visible", "provider_id", id)
		return nil, false
	}
	return provider, true
}

// apiProvidersList lists all providers
// @Summary      List providers
// @Description  Returns all configured provider instances.
// @Tags         Providers
// @Produce      json
// @Param        locale query string false "Locale"
// @Success      200 {array} providerView
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers [get]
func (h *Handler) apiProvidersList(w http.ResponseWriter, r *http.Request) {
	providers, err := h.gormProviderService.List(r.Context())
	if err != nil {
		h.logError("Provider listing fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	providers = h.visibleProviders(providers)
	out := make([]providerView, 0, len(providers))
	for _, provider := range providers {
		out = append(out, h.providerView(r, provider))
	}
	h.json(w, http.StatusOK, out)
}

// apiProvidersStats returns aggregated statistics for all providers
// @Summary      Get provider statistics
// @Description  Returns aggregated statistics for all providers (enabled cached model count, credential count). Never fetches from upstreams.
// @Tags         Providers
// @Produce      json
// @Success      200 {object} map[string]models.ProviderStats
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/stats [get]
func (h *Handler) apiProvidersStats(w http.ResponseWriter, r *http.Request) {
	providers, err := h.gormProviderService.List(r.Context())
	if err != nil {
		h.logError("Provider statistics read fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	providers = h.visibleProviders(providers)

	statistics := make(map[string]*models.ProviderStats)

	for _, provider := range providers {
		entry := &models.ProviderStats{}

		// Cache peek only: a stats read must never fetch from the upstream.
		views, err := h.gormModelInfoService.PeekMergedView(r.Context(), provider.ID)
		if err != nil {
			h.logError("Provider statistics read fails", "provider_id", provider.ID, "operation", "models", "error", err)
			h.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, view := range views {
			if !view.Disabled {
				entry.EnabledModelCount++
			}
		}

		credentials, err := h.gormCredentialService.ListByProvider(r.Context(), provider.ID)
		if err != nil {
			h.logError("Provider statistics read fails", "provider_id", provider.ID, "operation", "credentials", "error", err)
			h.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		entry.CredentialCount = len(credentials)

		statistics[provider.ID] = entry
	}

	h.json(w, http.StatusOK, statistics)
}

// apiProvidersCreate creates a new custom (OpenAI-compatible) provider instance.
// Plugin types are registered by plugins and seeded by the core; users
// cannot create rows for other types through this endpoint.
// @Summary      Create provider
// @Description  Creates a new custom OpenAI-compatible provider instance.
// @Tags         Providers
// @Accept       json
// @Produce      json
// @Param        body body models.ProviderInstanceCreateRequest true "Provider details"
// @Success      200 {object} models.ProviderInstance
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers [post]
func (h *Handler) apiProvidersCreate(w http.ResponseWriter, r *http.Request) {
	var body models.ProviderInstanceCreateRequest
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}

	if body.TypeKey != provider.TypeCustom {
		h.jsonErr(w, http.StatusBadRequest, "only custom providers can be created")
		return
	}

	instance, err := h.gormProviderService.Create(r.Context(), provider.CreateOptions{
		Name: body.Name, TypeKey: provider.TypeCustom,
		Config: body.Config, IconURL: body.IconURL,
	})
	if err != nil {
		h.serviceErr(w, http.StatusBadRequest, err)
		return
	}

	h.logInfo("Provider created", "provider_id", instance.ID)
	h.json(w, http.StatusOK, h.providerView(r, instance))
}

// apiProvidersUpdate updates an existing provider instance.
// @Summary      Update provider
// @Description  Updates a provider instance's details.
// @Tags         Providers
// @Accept       json
// @Produce      json
// @Param        id path string true "Provider ID"
// @Param        body body models.ProviderInstanceUpdateRequest true "Provider details"
// @Success      200 {object} models.ProviderInstance
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id} [put]
func (h *Handler) apiProvidersUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		h.jsonErr(w, http.StatusBadRequest, "id is required")
		return
	}

	existing, ok := h.loadVisibleProvider(r.Context(), id)
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}

	var body models.ProviderInstanceUpdateRequest
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}

	if existing.IsUIReadonly {
		// Seeded providers keep their managed identity (name, icon, base_url).
		// Config switches are accepted without a key whitelist; plugin settings
		// are preserved by gormProviderService.Update and network providers
		// keep pinned automation settings.
		if body.Name != "" && body.Name != existing.Name {
			h.jsonErr(w, http.StatusForbidden, "provider is managed automatically")
			return
		}
		var nextConfig map[string]any
		if body.Config != nil {
			nextConfig = map[string]any{}
			for key, value := range body.Config {
				if value != nil {
					nextConfig[key] = value
				}
			}
			delete(nextConfig, "base_url")
			if baseURL, ok := existing.Config["base_url"]; ok {
				nextConfig["base_url"] = baseURL
			}
			if existing.TypeKey == provider.TypeNetwork {
				nextConfig = provider.PinNetworkSettings(nextConfig)
			}
		}
		instance, err := h.gormProviderService.Update(r.Context(), id, provider.UpdateOptions{Name: existing.Name, Config: nextConfig, IconURL: existing.IconURL, Disabled: body.Disabled})
		if err != nil {
			h.serviceErr(w, http.StatusBadRequest, err)
			return
		}
		h.syncUpdatedProvider(r.Context(), id, body.Disabled)
		h.json(w, http.StatusOK, h.providerView(r, instance))
		return
	}

	instance, err := h.gormProviderService.Update(r.Context(), id, provider.UpdateOptions{
		Name: body.Name, Config: body.Config, IconURL: body.IconURL, Disabled: body.Disabled,
	})
	if err != nil {
		h.serviceErr(w, http.StatusBadRequest, err)
		return
	}
	h.syncUpdatedProvider(r.Context(), id, body.Disabled)
	h.json(w, http.StatusOK, h.providerView(r, instance))
}

// syncUpdatedProvider logs a provider update and rebuilds its managed
// virtual models: a disable drops them, an enable rebuilds them from the
// cache, and the sort_models switch reorders their members.
func (h *Handler) syncUpdatedProvider(ctx context.Context, id string, disabled *bool) {
	if disabled != nil {
		h.logInfo("Provider admin state changed", "provider_id", id, "disabled", *disabled)
	} else {
		h.logInfo("Provider updated", "provider_id", id)
	}
	if _, err := h.gormVirtualService.SyncProviderModels(ctx, id); err != nil {
		h.logWarn("Managed virtual model sync fails", "provider_id", id, "error", err)
	}
}

// apiProvidersDelete deletes a provider and cascades its credentials.
// @Summary      Delete provider
// @Description  Deletes a provider instance.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200 {object} object{message=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id} [delete]
func (h *Handler) apiProvidersDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		h.jsonErr(w, http.StatusBadRequest, "id is required")
		return
	}

	existing, ok := h.loadVisibleProvider(r.Context(), id)
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	// A network-backed row is deletable once no node offers it any more.
	if existing.IsUIReadonly && existing.TypeKey != provider.TypeNetwork {
		h.jsonErr(w, http.StatusForbidden, "provider is managed automatically")
		return
	}

	if err := h.gormProviderService.Delete(r.Context(), id); err != nil {
		if errors.Is(err, apierrors.ErrProviderOfferedByNetwork) {
			h.jsonErrCode(w, http.StatusConflict, errorCodeProviderOfferedByNetwork, err.Error())
			return
		}
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	h.logInfo("Provider deleted", "provider_id", id)
	h.json(w, http.StatusOK, map[string]string{"message": "provider deleted"})
}

// requestLocale selects the widget locale for schema requests: the explicit
// locale query value wins, the Accept-Language first tag serves as fallback.
func requestLocale(r *http.Request) string {
	return luaplugin.NegotiateLocale(r.URL.Query().Get("locale"), r.Header.Get("Accept-Language"))
}

// surfaceMethod is one way to add a credential.
type surfaceMethod struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	View   string `json:"view"`
	Reauth bool   `json:"reauth"`
}

// surfacePage is one provider page tab.
type surfacePage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"icon"`
	View  string `json:"view"`
}

// surfaceSettingsPage is one hash-routed settings page.
type surfaceSettingsPage struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	View   string   `json:"view"`
	Params []string `json:"params"`
}

// surfaceMeter is one declared meter.
type surfaceMeter struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Unit        string `json:"unit"`
	UnitTitle   string `json:"unit_title"`
	Scope       string `json:"scope"`
	Window      string `json:"window"`
	Hidden      bool   `json:"hidden"`
	// Overage is the price per unit beyond the limit, or null when the plan
	// has none. The meter list also returns null while the provider may not
	// use it.
	Overage *luaplugin.Overage `json:"overage"`
}

func newSurfaceMeter(plugin *luaplugin.Descriptor, meter luaplugin.MeterDescriptor, locale string) surfaceMeter {
	return surfaceMeter{
		Key: meter.Key, Title: plugin.Translate(meter.Title, locale), Description: plugin.Translate(meter.Description, locale),
		Unit: meter.Unit, UnitTitle: plugin.Translate(meter.UnitTitle, locale), Scope: meter.Scope, Window: meter.Window, Hidden: meter.Hidden,
		Overage: meter.Overage,
	}
}

// statusView is the status line a plugin set for a provider or a credential.
type statusView struct {
	Text   string `json:"text"`
	Tint   string `json:"tint"`
	Detail string `json:"detail"`
}

// pluginStatus translates a stored status line for display. It returns nil
// without a status and for providers without an enabled plugin.
func (h *Handler) pluginStatus(typeKey, statusJSON, locale string) *statusView {
	if statusJSON == "" || h.luaService == nil {
		return nil
	}
	pluginRecord, err := h.luaService.Lookup(typeKey)
	if err != nil {
		return nil
	}
	status, err := credential.DecodeStatus(statusJSON)
	if err != nil {
		h.logError("Plugin status read fails", "type_key", typeKey, "error", err)
		return nil
	}
	return &statusView{Text: pluginRecord.Descriptor.Translate(status.Text, locale), Tint: status.Tint, Detail: status.Detail}
}

// providerSurface is what the provider page renders: the views a plugin
// declares for each slot and the state the router keeps for the provider.
type providerSurface struct {
	CredentialsEnabled bool                  `json:"credentials_enabled"`
	CredentialMethods  []surfaceMethod       `json:"credential_methods"`
	SettingsView       string                `json:"settings_view"`
	SettingsPages      []surfaceSettingsPage `json:"settings_pages"`
	ProxiesEnabled     bool                  `json:"proxies_enabled"`
	AllowAutoPool      bool                  `json:"allow_auto_pool"`
	ProxyView          string                `json:"proxy_view"`
	Pages              []surfacePage         `json:"pages"`
	Meters             []surfaceMeter        `json:"meters"`
	Status             *statusView           `json:"status"`
	Migrating          bool                  `json:"migrating"`
	MigrationFailure   string                `json:"migration_failure"`
	PendingDeleteHooks int64                 `json:"pending_delete_hooks"`
}

// apiProviderSurface returns the view slots, meters and status of a provider.
// Providers without a plugin return an empty surface.
// @Summary      Get provider surface
// @Description  Returns the views, meters and status of a provider instance.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Param        locale query string false "Locale"
// @Success      200 {object} providerSurface
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/surface [get]
func (h *Handler) apiProviderSurface(w http.ResponseWriter, r *http.Request) {
	instance, ok := h.loadVisibleProvider(r.Context(), r.PathValue("id"))
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	surface := providerSurface{
		CredentialMethods: []surfaceMethod{}, Pages: []surfacePage{}, SettingsPages: []surfaceSettingsPage{}, Meters: []surfaceMeter{},
		CredentialsEnabled: h.gormProviderService.CredentialsEnabled(instance.TypeKey),
		ProxiesEnabled:     h.gormProviderService.ProxiesEnabled(instance.TypeKey),
		AllowAutoPool:      h.gormProviderService.ProxyHints(instance.TypeKey).AutoPoolAllowed(),
		Migrating:          instance.Migrating, MigrationFailure: instance.MigrationFailure,
	}
	if _, goBacked := h.gormProviderService.GoAdapterFor(instance.TypeKey); goBacked {
		h.json(w, http.StatusOK, surface)
		return
	}
	pluginRecord, descriptor, err := h.luaService.ProviderDescriptor(instance.TypeKey)
	if err != nil {
		h.logError("Provider surface read fails", "provider_id", instance.ID, "operation", "descriptor", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	locale := requestLocale(r)
	translate := func(text luaplugin.Text) string { return pluginRecord.Descriptor.Translate(text, locale) }
	surface.Status = h.pluginStatus(instance.TypeKey, instance.StatusJSON, locale)
	if descriptor.Credentials != nil {
		for _, method := range descriptor.Credentials.Methods {
			surface.CredentialMethods = append(surface.CredentialMethods, surfaceMethod{
				ID: method.ID, Label: translate(method.Label), View: method.View, Reauth: method.Reauth,
			})
		}
	}
	if descriptor.Settings != nil {
		surface.SettingsView = descriptor.Settings.View
		for _, page := range descriptor.Settings.Pages {
			params := page.Params
			if params == nil {
				params = []string{}
			}
			surface.SettingsPages = append(surface.SettingsPages, surfaceSettingsPage{
				ID: page.ID, Title: translate(page.Title), View: page.View, Params: params,
			})
		}
	}
	if descriptor.Proxy != nil {
		surface.ProxyView = descriptor.Proxy.View
	}
	for _, page := range descriptor.Pages {
		surface.Pages = append(surface.Pages, surfacePage{ID: page.ID, Title: translate(page.Title), Icon: page.Icon, View: page.View})
	}
	for _, meter := range descriptor.Meters {
		surface.Meters = append(surface.Meters, newSurfaceMeter(pluginRecord.Descriptor, meter, locale))
	}
	pending, err := h.luaService.PendingDeleteHooks(r.Context(), instance.ID)
	if err != nil {
		h.logError("Provider surface read fails", "provider_id", instance.ID, "operation", "delete_hooks", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	surface.PendingDeleteHooks = pending
	h.json(w, http.StatusOK, surface)
}

// apiProviderJobRun triggers one plugin job for a provider on demand.
// @Summary      Run provider job
// @Description  Triggers one colocated plugin job for a provider instance.
// @Tags         Providers
// @Param        id path string true "Provider ID"
// @Param        job path string true "Job name"
// @Success      200 {object} object{ok=bool}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/jobs/{job} [post]
func (h *Handler) apiProviderJobRun(w http.ResponseWriter, r *http.Request) {
	provider, ok := h.loadVisibleProvider(r.Context(), r.PathValue("id"))
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	if err := h.maintenanceService.RunJob(r.Context(), provider.ID, r.PathValue("job")); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logInfo("Provider job completed", "provider_id", provider.ID)
	h.json(w, http.StatusOK, map[string]any{"ok": true})
}
