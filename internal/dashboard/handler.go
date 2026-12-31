// Package dashboard serves the admin SPA and its backing JSON API.
//
// @title        llm-router API
// @version      0.4
// @description  OpenAI-compatible plus Anthropic-compatible LLM routing gateway.
// @description  Public AI surface (/v1, BearerAuth or x-api-key alias):
// @description  chat/completions, completions, embeddings, images/generations,
// @description  images/edits, images/variations, audio/speech,
// @description  audio/transcriptions (multipart or JSON input_audio),
// @description  audio/translations, moderations, videos submit/poll/content,
// @description  messages, messages/count_tokens, messages/batches, complete,
// @description  models list/retrieve (AccessRules-filtered; Anthropic shape
// @description  when anthropic-version is present), responses (+cancel,
// @description  input_items, compact, input_tokens), conversations (+items),
// @description  assistants, threads (+messages, runs, cancel,
// @description  submit_tool_outputs). Derivative-client aliases (Mistral
// @description  random_seed/output_dimension, Ollama options/format,
// @description  OpenRouter reasoning envelope) translate at the edge; no
// @description  separate paths. Deprecated upstream flags are ignored: prior
// @description  generation endpoints stay first-class, never deprecated:true.
// @description  Dashboard surface (/api/llm-router, SessionAuth) is unchanged.
//
// @securityDefinitions.apikey BearerAuth
// @in                          header
// @name                        Authorization
// @description                 Router token as "Bearer llmr_*".
//
// @securityDefinitions.apikey SessionAuth
// @in                          cookie
// @name                        llmr_session
// @description                 Dashboard login session cookie.
package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/TheSlopMachine/llm-router/internal/embedded"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/admin"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	configsvc "github.com/TheSlopMachine/llm-router/internal/services/config"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/datamanagement"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/maintenance"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/performance"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
	"github.com/TheSlopMachine/llm-router/internal/services/pricing"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
	"github.com/TheSlopMachine/llm-router/internal/services/ranking"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

//go:embed build/web.tar.zst
var embeddedWebArchive []byte

const (
	sessionCookie          = "llmr_session"
	maximumWebArchiveBytes = 64 << 20
	maxDashboardJSONBytes  = 4 << 20
	maxDashboardChatBytes  = 32 << 20
)

// Handler serves the admin dashboard.
type Handler struct {
	gormAdminService      *admin.GormService
	gormProviderService   *provider.GormService
	gormCredentialService *credential.GormService
	gormTokenService      *token.GormService
	gormModelInfoService  *modelinfo.GormService
	metricsService        *metrics.Service
	gormVirtualService    *virtual.GormService
	routerService         *router.Service
	configService         *configsvc.Service
	luaService            *luaplugin.Service
	repositoryService     *pluginrepo.Service
	proxyService          *proxypool.Service
	maintenanceService    *maintenance.GormService
	eventsService         *events.Service
	dockerService         *dockerhost.Service
	performanceService    *performance.Service
	rankingService        *ranking.Service
	pricingService        *pricing.Service
	exchangeRatesService  *exchangerates.Service
	accountingService     *accounting.Service
	metersService         *meters.Service
	budgetsService        *budgets.Service
	networkService        *network.Service
	// updater is nil without a lifecycle server: the update routes answer 503.
	updater Updater
	// dataGormService is the GORM data service constructed in New from
	// the GORM set.
	dataGormService *datamanagement.GormService
	logger          *slog.Logger
	// loginLimiter throttles repeated failed logins (built in New).
	loginLimiter *loginLimiter

	// devRedirect, when set, is the origin (e.g. "http://localhost:8080")
	// that browser navigations are 302-redirected to instead of being
	// served from the embedded build/web. Set via SetDevRedirect. See its
	// documentation comment for why this exists.
	devRedirect string

	// version is the build version reported by the status endpoint to
	// authenticated requests.
	version string
}

// SetDevRedirect configures the handler to 302-redirect any browser
// navigation that would otherwise fall through to the embedded SPA (i.e.
// everything not matched by a more specific route in Register) to origin
// instead, preserving path and query.
//
// This exists because `make start` never runs a real `vite build` — the
// embedded build/web directory is just a placeholder stub so the
// //go:embed directive has something to embed. Without this, hitting the
// backend port directly in dev (or any /login navigation
// not proxied to the dev server) serves that meaningless placeholder
// instead of the actual UI, which is only running on PORT in dev.
// Production builds never call this, so it has no effect there.
func (h *Handler) SetDevRedirect(origin string) {
	h.devRedirect = strings.TrimSuffix(origin, "/")
}

// IsAPIPath reports whether path targets a JSON API subtree (/api or /v1,
// bare or nested). API paths never redirect and never serve SPA HTML.
// The shared mux routes them before the SPA fallback; the fallback
// rechecks here as a second boundary.
func IsAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/") ||
		path == "/v1" || strings.HasPrefix(path, "/v1/")
}

// WriteUnknownEndpoint answers JSON 404 for unknown API paths, never
// dashboard HTML. Single definition shared by the SPA fallback and the
// admin listener catch-all.
func WriteUnknownEndpoint(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(models.ErrorResponse{Error: "unknown endpoint"})
}

// Register mounts every dashboard route: JSON API plus SPA.
func (h *Handler) Register(mux *http.ServeMux) {
	h.RegisterAPI(mux)
	h.RegisterSPA(mux)
}

// RegisterAPI mounts the JSON API routes (/api...). No SPA fallback:
// the admin listener serves API only and adds its own JSON catch-all.
func (h *Handler) RegisterAPI(mux *http.ServeMux) {
	// Auth endpoints
	mux.HandleFunc("POST /api/llm-router/login", h.apiLogin)
	mux.HandleFunc("POST /api/llm-router/logout", h.apiLogout)
	mux.HandleFunc("POST /api/llm-router/dashboard/admin/password", h.requireAuth(h.apiAdminChangePassword))
	mux.HandleFunc("GET /api/llm-router/status", h.apiStatus())

	// Events API (top-level, collision-free filter namespace)
	mux.HandleFunc("GET /api/events", h.requireAuth(h.apiEvents))

	// Dashboard APIs
	mux.HandleFunc("GET /api/llm-router/dashboard/providers", h.requireAuth(h.apiProvidersList))
	mux.HandleFunc("POST /api/llm-router/dashboard/providers", h.requireAuth(h.apiProvidersCreate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/providers/{id}", h.requireAuth(h.apiProvidersUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/providers/{id}", h.requireAuth(h.apiProvidersDelete))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/stats", h.requireAuth(h.apiProvidersStats))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/{id}/surface", h.requireAuth(h.apiProviderSurface))
	mux.HandleFunc("POST /api/llm-router/dashboard/providers/{id}/migration/retry", h.requireAuth(h.apiProviderMigrationRetry))

	mux.HandleFunc("GET /api/llm-router/dashboard/tokens", h.requireAuth(h.apiTokensList))
	mux.HandleFunc("POST /api/llm-router/dashboard/tokens", h.requireAuth(h.apiTokensCreate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/tokens/{id}", h.requireAuth(h.apiTokensUpdate))
	mux.HandleFunc("POST /api/llm-router/dashboard/tokens/{id}/regenerate", h.requireAuth(h.apiTokensRegenerate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/tokens/{id}", h.requireAuth(h.apiTokensDelete))

	mux.HandleFunc("GET /api/llm-router/dashboard/credentials", h.requireAuth(h.apiCredentialsList))
	mux.HandleFunc("POST /api/llm-router/dashboard/credentials", h.requireAuth(h.apiCredentialsCreate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/credentials/{id}", h.requireAuth(h.apiCredentialsUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/credentials/{id}", h.requireAuth(h.apiCredentialsDelete))
	mux.HandleFunc("POST /api/llm-router/dashboard/credentials/{id}/test", h.requireAuth(h.apiCredentialsTest))

	mux.HandleFunc("GET /api/llm-router/dashboard/models", h.requireAuth(h.apiModels))
	mux.HandleFunc("GET /api/llm-router/dashboard/models/available", h.requireAuth(h.apiAvailableModels))
	mux.HandleFunc("POST /api/llm-router/dashboard/models/test", h.requireAuth(h.apiModelTest))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/{id}/models", h.requireAuth(h.apiProviderModels))
	mux.HandleFunc("POST /api/llm-router/dashboard/providers/{id}/models/refresh", h.requireAuth(h.apiProviderModelsRefresh))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/{id}/virtual-models", h.requireAuth(h.apiProviderVirtualModels))
	mux.HandleFunc("POST /api/llm-router/dashboard/providers/{id}/virtual-models/sync", h.requireAuth(h.apiProviderVirtualModelsSync))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/{id}/virtual-models/settings", h.requireAuth(h.apiProviderVirtualSettings))
	mux.HandleFunc("PUT /api/llm-router/dashboard/providers/{id}/virtual-models/settings", h.requireAuth(h.apiProviderVirtualSettingsUpdate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/providers/{id}/models/{model...}", h.requireAuth(h.apiProviderModelSetOverride))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/providers/{id}/models/{model...}", h.requireAuth(h.apiProviderModelDeleteOverride))

	// Proxy pool
	mux.HandleFunc("GET /api/llm-router/dashboard/proxies", h.requireAuth(h.apiProxiesList))
	mux.HandleFunc("POST /api/llm-router/dashboard/proxies/refresh", h.requireAuth(h.apiProxyRefresh))
	mux.HandleFunc("GET /api/llm-router/dashboard/proxy-sources", h.requireAuth(h.apiProxySources))
	mux.HandleFunc("GET /api/llm-router/dashboard/proxy/status", h.requireAuth(h.apiProxyStatus))
	mux.HandleFunc("POST /api/llm-router/dashboard/proxy/recheck-banned", h.requireAuth(h.apiProxyRecheckBanned))
	mux.HandleFunc("POST /api/llm-router/dashboard/proxy/force-foreground", h.requireAuth(h.apiProxyForceForeground))
	mux.HandleFunc("GET /api/llm-router/dashboard/proxy-pools", h.requireAuth(h.apiProxyPoolsList))
	mux.HandleFunc("POST /api/llm-router/dashboard/proxy-pools", h.requireAuth(h.apiProxyPoolsSave))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/proxy-pools/{id}", h.requireAuth(h.apiProxyPoolsDelete))

	// Plugin jobs
	mux.HandleFunc("POST /api/llm-router/dashboard/providers/{id}/jobs/{job}", h.requireAuth(h.apiProviderJobRun))

	// Virtual model APIs
	mux.HandleFunc("GET /api/llm-router/dashboard/virtual-models", h.requireAuth(h.apiVirtualModelsList))
	mux.HandleFunc("POST /api/llm-router/dashboard/virtual-models", h.requireAuth(h.apiVirtualModelsCreate))
	mux.HandleFunc("GET /api/llm-router/dashboard/virtual-models/{id}", h.requireAuth(h.apiVirtualModelsGet))
	mux.HandleFunc("PUT /api/llm-router/dashboard/virtual-models/{id}", h.requireAuth(h.apiVirtualModelsUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/virtual-models/{id}", h.requireAuth(h.apiVirtualModelsDelete))

	// Metrics APIs
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/usage", h.requireAuth(h.apiMetricsUsage))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/period", h.requireAuth(h.apiMetricsPeriod))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/models", h.requireAuth(h.apiMetricsModels))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/last-activity", h.requireAuth(h.apiMetricsLastActivity))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/performance", h.requireAuth(h.apiMetricsPerformance))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/meters", h.requireAuth(h.apiMetricsMeters))
	mux.HandleFunc("GET /api/llm-router/dashboard/metrics/spend", h.requireAuth(h.apiMetricsSpend))
	mux.HandleFunc("GET /api/llm-router/dashboard/meters", h.requireAuth(h.apiMetersList))
	mux.HandleFunc("GET /api/llm-router/dashboard/budgets", h.requireAuth(h.apiBudgetsList))
	mux.HandleFunc("POST /api/llm-router/dashboard/budgets", h.requireAuth(h.apiBudgetsCreate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/budgets/{id}", h.requireAuth(h.apiBudgetsUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/budgets/{id}", h.requireAuth(h.apiBudgetsDelete))
	mux.HandleFunc("GET /api/llm-router/dashboard/ranking", h.requireAuth(h.apiRanking))
	mux.HandleFunc("GET /api/llm-router/dashboard/pricing/status", h.requireAuth(h.apiPricingStatus))
	mux.HandleFunc("GET /api/llm-router/dashboard/exchange-rates/status", h.requireAuth(h.apiExchangeRatesStatus))
	mux.HandleFunc("GET /api/llm-router/dashboard/tokens/usage", h.requireAuth(h.apiTokenUsage))

	// Router network endpoints
	h.registerNetworkRoutes(mux)

	// Plugin views
	mux.HandleFunc("POST /api/llm-router/dashboard/views", h.requireAuth(h.apiViewOpen))
	mux.HandleFunc("GET /api/llm-router/dashboard/views/{session}/stream", h.requireAuth(h.apiViewStream))
	mux.HandleFunc("POST /api/llm-router/dashboard/views/{session}/events", h.requireAuth(h.apiViewEvent))
	mux.HandleFunc("POST /api/llm-router/dashboard/views/{session}/data", h.requireAuth(h.apiViewData))
	mux.HandleFunc("POST /api/llm-router/dashboard/views/{session}/uploads", h.requireAuth(h.apiViewUpload))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/views/{session}", h.requireAuth(h.apiViewClose))

	// Plugin endpoints
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins", h.requireAuth(h.apiPluginsList))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugins/install-file", h.requireAuth(h.apiPluginsInstallFile))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugins/preview-file", h.requireAuth(h.apiPluginsPreviewFile))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugins/install-from-repo", h.requireAuth(h.apiPluginsInstallFromRepo))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins/{id}", h.requireAuth(h.apiPluginsGet))
	mux.HandleFunc("PUT /api/llm-router/dashboard/plugins/{id}", h.requireAuth(h.apiPluginsUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/plugins/{id}", h.requireAuth(h.apiPluginsDelete))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins/{id}/source", h.requireAuth(h.apiPluginsSource))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins/{id}/logs", h.requireAuth(h.apiPluginsLogs))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins/{id}/crashes", h.requireAuth(h.apiPluginsCrashes))

	// Plugin store endpoints
	mux.HandleFunc("GET /api/llm-router/dashboard/plugin-repos", h.requireAuth(h.apiReposList))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugin-repos", h.requireAuth(h.apiReposAdd))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/plugin-repos/{id}", h.requireAuth(h.apiReposDelete))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugin-repos/{id}/files", h.requireAuth(h.apiReposFiles))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugin-repos/{id}/sync", h.requireAuth(h.apiRepoSync))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugin-repos/{id}/versions", h.requireAuth(h.apiRepoVersions))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugin-store/search", h.requireAuth(h.apiStoreSearch))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugin-store/updates", h.requireAuth(h.apiStoreUpdates))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugin-store/refresh", h.requireAuth(h.apiStoreRefresh))

	// Docker host
	mux.HandleFunc("GET /api/llm-router/dashboard/docker/connection", h.requireAuth(h.apiDockerConnectionGet))
	mux.HandleFunc("PUT /api/llm-router/dashboard/docker/connection", h.requireAuth(h.apiDockerConnectionPut))
	mux.HandleFunc("POST /api/llm-router/dashboard/docker/connection/test", h.requireAuth(h.apiDockerConnectionTest))
	mux.HandleFunc("POST /api/llm-router/dashboard/docker/host-key", h.requireAuth(h.apiDockerHostKeyScan))
	h.registerDockerPlatformRoutes(mux)
	mux.HandleFunc("GET /api/llm-router/dashboard/docker/registries", h.requireAuth(h.apiDockerRegistriesList))
	mux.HandleFunc("PUT /api/llm-router/dashboard/docker/registries/{host}", h.requireAuth(h.apiDockerRegistryPut))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/docker/registries/{host}", h.requireAuth(h.apiDockerRegistryDelete))
	mux.HandleFunc("GET /api/llm-router/dashboard/providers/{id}/docker", h.requireAuth(h.apiProviderDocker))
	mux.HandleFunc("PUT /api/llm-router/dashboard/plugins/{id}/docker/limits", h.requireAuth(h.apiPluginDockerLimitsPut))
	mux.HandleFunc("POST /api/llm-router/dashboard/plugins/{id}/docker/containers/{action}", h.requireAuth(h.apiPluginDockerAction))
	mux.HandleFunc("GET /api/llm-router/dashboard/plugins/{id}/docker/logs", h.requireAuth(h.apiPluginDockerLogs))

	// Self-update
	mux.HandleFunc("GET /api/llm-router/dashboard/update", h.requireAuth(h.apiUpdateStatus))
	mux.HandleFunc("POST /api/llm-router/dashboard/update", h.requireAuth(h.apiUpdateStart))

	// Router configuration (instance-wide)
	mux.HandleFunc("GET /api/llm-router/dashboard/config", h.requireAuth(h.apiConfigGet))
	mux.HandleFunc("PUT /api/llm-router/dashboard/config", h.requireAuth(h.apiConfigPut))

	// Data management
	mux.HandleFunc("GET /api/llm-router/dashboard/data/stats", h.requireAuth(h.apiDataStats))
	mux.HandleFunc("GET /api/llm-router/dashboard/data/clear", h.requireAuth(h.apiDataClearStats))
	mux.HandleFunc("POST /api/llm-router/dashboard/data/export", h.requireAuth(h.apiBackupExport))
	mux.HandleFunc("POST /api/llm-router/dashboard/data/import/preview", h.requireAuth(h.apiBackupPreview))
	mux.HandleFunc("POST /api/llm-router/dashboard/data/import", h.requireAuth(h.apiBackupImport))
	mux.HandleFunc("GET /api/llm-router/dashboard/data/orphans/credentials", h.requireAuth(h.apiOrphanCredentialsList))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/data/orphans/credentials/{id}", h.requireAuth(h.apiOrphanCredentialDelete))
	mux.HandleFunc("POST /api/llm-router/dashboard/data/cache/clear", h.requireAuth(h.apiCacheClear))
	mux.HandleFunc("POST /api/llm-router/dashboard/data/{category}/clear", h.requireAuth(h.apiDataClear))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/providers/{id}/purge", h.requireAuth(h.apiProviderPurge))

	// Chat proxy (dashboard session -> router, no token required)
	mux.HandleFunc("POST /api/llm-router/dashboard/chat/completions", h.requireAuth(h.apiChatCompletions))
}

// RegisterSPA mounts asset files plus the SPA fallback.
func (h *Handler) RegisterSPA(mux *http.ServeMux) {
	var (
		bundleOnce  sync.Once
		webRoot     fs.FS
		indexBytes  []byte
		fileServer  http.Handler
		bundleError error
	)
	loadBundle := func() error {
		bundleOnce.Do(func() {
			webRoot, bundleError = embedded.OpenTarZstdFS(embeddedWebArchive, maximumWebArchiveBytes)
			if bundleError != nil {
				return
			}
			indexBytes, bundleError = fs.ReadFile(webRoot, "index.html")
			if bundleError != nil {
				return
			}
			fileServer = http.FileServer(http.FS(webRoot))
		})
		return bundleError
	}

	serveAsset := func(w http.ResponseWriter, r *http.Request) {
		if err := loadBundle(); err != nil {
			h.logError("Dashboard bundle unpack fails", "error", err)
			http.Error(w, "dashboard assets unavailable", http.StatusInternalServerError)
			return
		}
		fileServer.ServeHTTP(w, r)
	}

	// SPA asset files
	mux.HandleFunc("GET /assets/", serveAsset)
	mux.HandleFunc("GET /icons/", serveAsset)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Unknown API paths are a JSON 404, never an SPA redirect: in dev the
		// Vite proxy would otherwise follow the redirect back into itself.
		// /v1 is guarded here too so a mis-dispatched API path still
		// returns JSON, never dashboard HTML.
		if IsAPIPath(r.URL.Path) {
			WriteUnknownEndpoint(w, r)
			return
		}
		if h.devRedirect != "" {
			target := h.devRedirect + r.URL.Path
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}

		if err := loadBundle(); err != nil {
			h.logError("Dashboard bundle unpack fails", "error", err)
			http.Error(w, "dashboard assets unavailable", http.StatusInternalServerError)
			return
		}

		serveIndex := func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(indexBytes)
		}

		if r.URL.Path == "/" {
			serveIndex(w)
			return
		}

		file, err := webRoot.Open(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			// File not found - serve index.html for SPA client-side routing
			serveIndex(w)
			return
		}
		defer file.Close()

		fileInfo, err := file.Stat()
		if err != nil || fileInfo.IsDir() {
			// Error or directory - serve index.html for SPA client-side routing
			serveIndex(w)
			return
		}

		http.ServeContent(w, r, fileInfo.Name(), fileInfo.ModTime(), file.(io.ReadSeeker))
	})
}

func (h *Handler) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The admin listener answers without authentication; the source
		// in the request context decides, never construction flags.
		if requestsource.SourceFromContext(r.Context()) == requestsource.RequestSourcePrivate {
			next(w, r)
			return
		}
		c, err := r.Cookie(sessionCookie)
		if err != nil || c.Value == "" {
			h.logDebug("Authentication required", "endpoint", r.URL.Path)
			h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
			return
		}
		session, ok := h.gormAdminService.ValidateSession(r.Context(), c.Value)
		if !ok {
			h.logDebug("Authentication required", "endpoint", r.URL.Path)
			h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
			return
		}
		// A refreshed remembered session reissues its persistent cookie so
		// the browser keeps it as long as the server does.
		if session.Refreshed && session.RememberMe {
			setSessionCookie(w, r, c.Value, session)
		}
		next(w, r)
	}
}

func (h *Handler) decodeJSONBody(w http.ResponseWriter, r *http.Request, target any, maxBytes int64, errorMessage string) bool {
	if r.Body == nil {
		h.jsonErr(w, http.StatusBadRequest, errorMessage)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := json.NewDecoder(r.Body).Decode(target); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.jsonErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		h.jsonErr(w, http.StatusBadRequest, errorMessage)
		return false
	}
	return true
}

func (h *Handler) json(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func (h *Handler) jsonErr(w http.ResponseWriter, status int, message string) {
	h.jsonErrCode(w, status, "", message)
}

// Error codes of dashboard responses: the UI branches on these, never on message text.
const (
	errorCodeUnauthenticated       = "unauthenticated"
	errorCodeAlreadyExists         = "already_exists"
	errorCodeConcurrentUpdate      = "concurrent_update"
	errorCodeAutoProxyPoolRejected = "auto_proxy_pool_rejected"
	errorCodeViewSessionMissing    = "view_session_missing"
	errorCodeViewStale             = "view_stale"
	errorCodeViewBusy              = "view_busy"
	errorCodeViewRejected          = "view_rejected"
	errorCodeViewSlot              = "view_slot"
	errorCodeViewSessionLimit      = "view_session_limit"
)

func (h *Handler) jsonErrCode(w http.ResponseWriter, status int, code string, message string) {
	h.json(w, status, models.ErrorResponse{Error: message, Code: code})
}

// serviceErr answers a failed service call. A duplicate or a stale version is a 409 with its code;
// any other error keeps the given status.
func (h *Handler) serviceErr(w http.ResponseWriter, status int, err error) {
	switch {
	case errors.Is(err, apierrors.ErrAlreadyExists):
		h.jsonErrCode(w, http.StatusConflict, errorCodeAlreadyExists, err.Error())
	case errors.Is(err, apierrors.ErrConcurrentUpdate):
		h.jsonErrCode(w, http.StatusConflict, errorCodeConcurrentUpdate, err.Error())
	case errors.Is(err, apierrors.ErrAutoProxyPoolRejected):
		h.jsonErrCode(w, http.StatusBadRequest, errorCodeAutoProxyPoolRejected, err.Error())
	default:
		h.jsonErr(w, status, err.Error())
	}
}

// logAt records one event. Nil-safe: handlers run without a configured
// logger in tests.
func (h *Handler) logAt(level slog.Level, message string, keysAndValues ...any) {
	if h == nil || h.logger == nil {
		return
	}
	h.logger.Log(context.Background(), level, message, keysAndValues...)
}

// logDebug records flow and troubleshooting events.
func (h *Handler) logDebug(message string, keysAndValues ...any) {
	h.logAt(slog.LevelDebug, message, keysAndValues...)
}

// logInfo records successful mutations.
func (h *Handler) logInfo(message string, keysAndValues ...any) {
	h.logAt(slog.LevelInfo, message, keysAndValues...)
}

// logWarn records handled failover.
func (h *Handler) logWarn(message string, keysAndValues ...any) {
	h.logAt(slog.LevelWarn, message, keysAndValues...)
}

// logError records terminal failures.
func (h *Handler) logError(message string, keysAndValues ...any) {
	h.logAt(slog.LevelError, message, keysAndValues...)
}

// logFailure records a failed request at the level its status implies: a
// server fault is an error, a conflict or a denial a warning, any other
// client-side failure debug.
func (h *Handler) logFailure(status int, message string, keysAndValues ...any) {
	switch {
	case status >= http.StatusInternalServerError:
		h.logError(message, keysAndValues...)
	case status == http.StatusConflict, status == http.StatusUnauthorized, status == http.StatusForbidden:
		h.logWarn(message, keysAndValues...)
	default:
		h.logDebug(message, keysAndValues...)
	}
}

// failService logs and answers a failed service call. The log level follows
// the status the client receives, conflicts included.
func (h *Handler) failService(w http.ResponseWriter, status int, message string, err error, keysAndValues ...any) {
	if errors.Is(err, apierrors.ErrAlreadyExists) || errors.Is(err, apierrors.ErrConcurrentUpdate) {
		status = http.StatusConflict
	}
	h.logFailure(status, message, append(keysAndValues, "error", err)...)
	h.serviceErr(w, status, err)
}
