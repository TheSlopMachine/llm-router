// Package server wires all services together and starts the HTTP servers.
// The public listener serves dashboard SPA, dashboard JSON API (/api) and
// /v1 API with authentication enforced. The optional admin listener serves
// the same JSON API without authentication and binds loopback only. The
// server refuses to start while the dashboard password is unset. Route tables live in httpapi and mount on both.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/TheSlopMachine/lifecycle/version"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	v1 "github.com/TheSlopMachine/llm-router/internal/api/v1"
	"github.com/TheSlopMachine/llm-router/internal/config"
	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/dashboard"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	"github.com/TheSlopMachine/llm-router/internal/httpapi"
	"github.com/TheSlopMachine/llm-router/internal/logging"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/admin"
	"github.com/TheSlopMachine/llm-router/internal/services/batches"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	configservice "github.com/TheSlopMachine/llm-router/internal/services/config"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/events"
	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/healthcheck"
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
	"github.com/TheSlopMachine/llm-router/internal/services/responses"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
	networkadapter "github.com/TheSlopMachine/llm-router/providers/network"
	virtualadapter "github.com/TheSlopMachine/llm-router/providers/virtual"
)

// Server is the fully-wired llm-router application: one public listener
// plus an optional loopback-only admin listener answering the same JSON
// API without authentication.
type Server struct {
	applicationConfig  *config.Config
	sqliteDatabase     *db.Database
	sqlitePath         string
	logger             *slog.Logger
	httpServer         *http.Server
	adminServer        *http.Server
	maintenanceService *maintenance.GormService
	metricsService     *metrics.Service
	meterService       *meters.Service
	budgetsService     *budgets.Service
	performanceService *performance.Service
	proxyService       *proxypool.Service
	blobStore          *blobstore.Store
	luaService         *luaplugin.Service
	modelInfoService   *modelinfo.GormService
	eventsService      *events.Service
	dockerService      *dockerhost.Service
	networkService     *network.Service
	// datasets are the public data files that download every day.
	datasets []interface{ Start(ctx context.Context) }
}

// New builds the full Server from config. The SQLite file at DBPath owns
// durable configuration; the file at CachePath owns rebuildable cache
// state; the file at EventsPath owns operator telemetry. All start empty
// on first run; built-in rows seed into the database file. The dashboard
// reports and starts updates through updater.
func New(applicationConfig *config.Config, logger *slog.Logger, updater dashboard.Updater) (*Server, error) {
	sqlitePath := applicationConfig.DBPath
	cachePath := applicationConfig.CachePath
	eventsPath := applicationConfig.EventsPath
	// The credential key installs before the databases open: migration 7
	// and every credential read need it.
	created, err := credentialcipher.InstallConfigured(applicationConfig.CredentialsKey, applicationConfig.CredentialsKeyFile)
	if err != nil {
		return nil, fmt.Errorf("install credential encryption key: %w", err)
	}
	if created && logger != nil {
		logger.Warn("Credential encryption key created", "detail", applicationConfig.CredentialsKeyFile, "reason", "back up this file: credentials cannot be decrypted without it")
	}
	sqliteDatabase, err := db.OpenSQLite(context.Background(), sqlitePath, cachePath, eventsPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}
	cleanupOnError := true
	var metricsService *metrics.Service
	var performanceService *performance.Service
	var meterService *meters.Service
	var blobStore *blobstore.Store
	defer func() {
		if !cleanupOnError {
			return
		}
		if blobStore != nil {
			blobStore.Close()
		}
		if meterService != nil {
			meterService.Stop()
		}
		if performanceService != nil {
			performanceService.Stop()
		}
		if metricsService != nil {
			metricsService.Stop()
		}
		_ = sqliteDatabase.Close()
	}()
	adminService := admin.NewGorm(sqliteDatabase)
	adminService.SetLogger(logger)
	// The dashboard password comes from the CLI only, so an instance without
	// one never serves: nobody on the network can claim it first.
	passwordSet, err := adminService.HasPassword(context.Background())
	if err != nil {
		return nil, fmt.Errorf("check dashboard password: %w", err)
	}
	if !passwordSet {
		return nil, admin.ErrPasswordNotSet
	}

	listenAddr := applicationConfig.Addr
	if listenAddr == "" {
		return nil, fmt.Errorf("listen address is required")
	}

	luaService, err := luaplugin.New(sqliteDatabase, logger)
	if err != nil {
		return nil, fmt.Errorf("init plugin service: %w", err)
	}
	blobDir := filepath.Join(filepath.Dir(cachePath), "blobs")
	blobStore, err = blobstore.New(blobstore.Config{
		Dir:            blobDir,
		MaxMemoryBytes: applicationConfig.BlobMemoryLimit,
		MaxDiskBytes:   applicationConfig.BlobDiskLimit,
		DefaultTTL:     applicationConfig.BlobTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("init blob store: %w", err)
	}
	luaService.SetBlobStore(blobStore)
	luaService.SetLimits(luaplugin.Limits{
		StateMemory:   applicationConfig.LuaStateMemoryLimit,
		StateRetained: applicationConfig.LuaStateRetainedLimit,
		PluginIdle:    applicationConfig.LuaPluginIdleMemoryLimit,
		StateIdle:     applicationConfig.LuaStateIdleTimeout,
		IdlePerBucket: applicationConfig.LuaPoolBucketSize,
	})

	providerService := provider.NewGorm(sqliteDatabase)
	providerService.SetLogger(logger)
	providerService.SetLuaService(luaService)
	luaService.SetOnTypesRemoved(providerService.DeleteByTypes)
	luaService.SetProvidersEnabled(providerService.AnyEnabled)
	genericAdapter := &generic.Adapter{}
	genericAdapter.SetLogger(logger)
	providerService.RegisterGoAdapter(genericAdapter)
	if err := providerService.EnsureSeeded(context.Background()); err != nil {
		return nil, fmt.Errorf("seed providers: %w", err)
	}

	tokenService := token.NewGorm(sqliteDatabase)
	tokenService.SetLogger(logger)
	credentialService := credential.NewGorm(sqliteDatabase, providerService)
	credentialService.SetLogger(logger)
	modelInfoService := modelinfo.NewGorm(sqliteDatabase, providerService, credentialService, 1*time.Hour)
	virtualService := virtual.NewGorm(sqliteDatabase, providerService, modelInfoService)
	configService := configservice.New(sqliteDatabase)
	configService.SetLogger(logger)
	if logger != nil {
		if handler, ok := logger.Handler().(*logging.EventsHandler); ok {
			applyLogLevel := func(stored string) {
				target := applicationConfig.LogLevel.SlogLevel()
				if stored != "" {
					parsed, parseErr := config.ParseLogLevel(stored)
					if parseErr != nil {
						logger.Warn("Stored log level ignored", "detail", stored, "error", parseErr)
						return
					}
					target = parsed.SlogLevel()
				}
				handler.SetLevel(target)
			}
			storedLevel, levelErr := configService.LogLevel(context.Background())
			if levelErr != nil {
				return nil, fmt.Errorf("read stored log level: %w", levelErr)
			}
			applyLogLevel(storedLevel)
			configService.SetOnLogLevel(applyLogLevel)
		}
	}
	repositoryService := pluginrepo.New(sqliteDatabase)
	repositoryService.SetLogger(logger)
	repositoryService.SetDescriber(func(ctx context.Context, source []byte, libraries []luaplugin.Library) (luaplugin.Description, error) {
		return luaService.Describe(ctx, source, luaplugin.PluginOrigin{}, libraries)
	})
	luaService.SetLibraryResolver(repositoryService.ResolveLibrary)
	if err := repositoryService.EnsureBuiltinRepos(); err != nil {
		return nil, fmt.Errorf("seed built-in plugin repos: %w", err)
	}
	videoJobsService := videojobs.New(sqliteDatabase)
	videoJobsService.SetLogger(logger)

	// Proxy subsystem first: the plugin runtime and dashboard both read
	// from it. Provider request routing never consults it: plugins query
	// read-only and assign proxy_url per request.
	proxyService, err := proxypool.New(sqliteDatabase)
	if err != nil {
		return nil, fmt.Errorf("init proxy cache: %w", err)
	}
	proxyService.SetLogger(logger)
	proxyService.SetSourceHandlers(luaService.ProxySourceKeys, luaService.FetchProxies)
	proxyService.SetProviderProxyLookup(func(ctx context.Context, providerID string) (models.ProviderProxyConfig, error) {
		instance, err := providerService.Get(ctx, providerID)
		if err != nil {
			return models.ProviderProxyConfig{}, err
		}
		return models.ParseProviderProxyConfig(instance.Config)
	})
	proxyService.SetProviderHintsLookup(func(ctx context.Context, providerID string) (models.ProviderProxyHints, error) {
		instance, err := providerService.Get(ctx, providerID)
		if err != nil {
			return models.ProviderProxyHints{}, err
		}
		return providerService.ProxyHints(instance.TypeKey), nil
	})
	genericAdapter.SetProxyService(proxyService)
	genericAdapter.SetDirectIPv6(configService.DirectIPv6)
	proxyService.SetDirectIPv6(configService.DirectIPv6)
	luaService.SetDirectIPv6(configService.DirectIPv6)
	luaService.SetMaxUploadBytes(configService.MaxUploadBytes)
	luaService.SetFetchRemoteURLs(configService.FetchRemoteURLs)
	repositoryService.SetDirectIPv6(configService.DirectIPv6)

	responsesService := responses.NewGormService(sqliteDatabase.Cache)
	responsesService.SetLogger(logger)
	batchesService := batches.NewSQLiteService(sqliteDatabase)
	batchesService.SetLogger(logger)
	routerService := router.New(providerService, credentialService, modelInfoService, videoJobsService, responsesService, batchesService, logger)
	routerService.SetDialogueTracker(dialogue.NewTracker(luaService, logger))
	virtualAdapter := virtualadapter.New(routerService, virtualService, logger)
	providerService.RegisterGoAdapter(virtualAdapter)
	healthService := healthcheck.NewGormService(sqliteDatabase, luaService, credentialService)
	healthService.SetLogger(logger)
	exchangeRatesService := exchangerates.New(sqliteDatabase)
	exchangeRatesService.SetLogger(logger)
	if err := exchangeRatesService.Load(context.Background()); err != nil {
		logger.Warn("Dataset load fails", "subsystem", exchangerates.DatasetName, "error", err)
	}
	pricingService := pricing.New(sqliteDatabase)
	pricingService.SetLogger(logger)
	if err := pricingService.Load(context.Background()); err != nil {
		logger.Warn("Dataset load fails", "subsystem", pricing.DatasetName, "error", err)
	}
	meterService = meters.New(sqliteDatabase, providerService.Meters, exchangeRatesService, logger)
	meterService.SetCalendar(configService.Calendar)
	meterService.SetRetention(applicationConfig.MetricsRetention)
	if err := meterService.Load(context.Background()); err != nil {
		return nil, fmt.Errorf("load meter states: %w", err)
	}
	meterService.Start()
	networkService := network.New(network.Dependencies{
		Database:      sqliteDatabase,
		Providers:     providerService,
		Credentials:   credentialService,
		Health:        healthService,
		ModelInfo:     modelInfoService,
		Meters:        meterService,
		RouterVersion: applicationConfig.Version,
		Logger:        logger,
	})
	providerService.RegisterGoAdapter(networkadapter.New())
	providerService.SetNetworkOffers(networkService.OffersProvider)
	modelInfoService.SetPeerCatalog(networkService.PeerModels)
	routerService.SetNetwork(networkService)
	luaService.SetHealthTrigger(healthService)
	luaService.SetMarkDead(proxyService.MarkDead)
	luaService.SetProxyService(proxyService)
	luaService.SetUsageRecorder(meterService)
	meterService.SetPublisher(luaService.Publish)
	luaService.SetModelMissing(func(providerID, model string) {
		if _, err := modelInfoService.RemoveModel(context.Background(), providerID, model); err != nil {
			logger.Warn("Missing model removal fails", "provider_id", providerID, "model", model, "error", err)
		}
	})
	dockerService := dockerhost.New(sqliteDatabase)
	dockerService.SetLogger(logger)
	dockerService.SetPolicySource(luaService.DockerPolicies)
	dockerService.SetContainerChangedHook(luaService.PublishDocker)
	dockerService.SetProxyRouter(proxyService)
	dockerService.SetRoutePolicyProvider(&dockerRoutePolicyProvider{
		luaService:      luaService,
		providerService: providerService,
		proxyService:    proxyService,
	})
	luaService.SetDocker(dockerService)
	performanceService, err = performance.New(performance.Options{
		Docker:        dockerService,
		DatabasePaths: []string{sqlitePath, cachePath, eventsPath},
		PluginNames:   luaService.PluginNames,
		Logger:        logger,
	})
	if err != nil {
		return nil, err
	}

	maintenanceService := maintenance.NewGormService(luaService, providerService, logger)
	luaService.SetJobTrigger(maintenanceService.TriggerJob)
	maintenanceService.SetModelInfoService(modelInfoService)
	maintenanceService.SetVirtualSyncer(virtualService)
	maintenanceService.SetModelProber(routerService)
	routerService.SetModelVerifier(maintenanceService)
	maintenanceService.SetSessionCleanup(adminService.CleanupExpiredSessions)
	maintenanceService.SetPluginAutoUpdater(configService.PluginsAutoUpdate, repositoryService, luaService)
	maintenanceService.SetCacheCleanup(func(ctx context.Context) error {
		storageRemoved, storageError := luaService.PruneExpiredStorageSQLite(ctx)
		if storageError != nil {
			logger.Warn("Expired plugin storage prune fails", "error", storageError)
		} else if storageRemoved > 0 {
			logger.Debug("Expired plugin storage prune completes", "count", storageRemoved)
		}
		return storageError
	})
	metricsService = metrics.New(sqliteDatabase, logger)
	metricsService.SetCalendar(configService.Calendar)
	metricsService.SetRetention(applicationConfig.MetricsRetention)
	metricsService.Start()
	budgetsService := budgets.New(sqliteDatabase, metricsService, logger)
	if err := budgetsService.Refresh(context.Background()); err != nil {
		return nil, fmt.Errorf("load budgets: %w", err)
	}
	catalogPrice := func(modelName string) *models.ModelPricing { return pricingService.Current().Find(modelName) }
	modelInfoService.SetPriceCatalog(catalogPrice)
	accountingService := accounting.New(accounting.Dependencies{
		Metrics: metricsService, Cards: modelInfoService, Rates: exchangeRatesService,
		Meters: meterService, Budgets: budgetsService, Logger: logger, Catalog: catalogPrice,
	})
	routerService.SetAccounting(accountingService)

	eventsService, err := events.New(sqliteDatabase, applicationConfig.EventsRetentionDays)
	if err != nil {
		return nil, fmt.Errorf("init events service: %w", err)
	}
	eventsService.SetLogger(logger)
	if handler, ok := logger.Handler().(*logging.EventsHandler); ok {
		handler.SetService(eventsService)
	}
	if err := eventsService.Prune(context.Background()); err != nil && logger != nil {
		logger.Warn("Events prune fails", "error", err)
	} else if logger != nil {
		logger.Debug("Events prune completes")
	}

	modelInfoService.SetLogger(logger)
	virtualService.SetLogger(logger)

	rankingService := ranking.New(sqliteDatabase)
	rankingService.SetLogger(logger)
	if err := rankingService.Load(context.Background()); err != nil {
		logger.Warn("Dataset load fails", "subsystem", ranking.DatasetName, "error", err)
	}
	modelInfoService.SetRanking(rankingService)
	rankingService.OnChange(func(ctx context.Context) {
		if err := virtualService.SyncAllProviders(ctx); err != nil {
			logger.Warn("Managed virtual model sync fails", "subsystem", "ranking", "error", err)
		}
	})

	startupCleanup(logger, credentialService, providerService)

	wireInvalidation(logger, providerService, credentialService, modelInfoService, luaService, proxyService, dockerService, meterService, genericAdapter)

	dashboardHandler, err := dashboard.New(dashboard.Params{
		AdminSvc: adminService, ProviderSvc: providerService, CredSvc: credentialService,
		TokenSvc: tokenService, ModelInfoSvc: modelInfoService, MetricsSvc: metricsService,
		VirtualSvc: virtualService, RouterSvc: routerService, ConfigSvc: configService,
		LuaSvc: luaService, RepoSvc: repositoryService, ProxySvc: proxyService, MaintSvc: maintenanceService,
		EventsSvc:      eventsService,
		DockerSvc:      dockerService,
		PerformanceSvc: performanceService,
		RankingSvc:     rankingService,
		PricingSvc:     pricingService, ExchangeRatesSvc: exchangeRatesService,
		AccountingSvc: accountingService, MetersSvc: meterService, BudgetsSvc: budgetsService,
		NetworkSvc: networkService,
		Updater:    updater,
		Logger:     logger,
		Version:    applicationConfig.Version,
	})
	if err != nil {
		return nil, fmt.Errorf("build dashboard handler: %w", err)
	}
	if applicationConfig.DevUIRedirect != "" {
		dashboardHandler.SetDevRedirect(applicationConfig.DevUIRedirect)
	}

	apiV1 := v1.New(v1.Params{
		Tokens: tokenService, RouterSvc: routerService, AccountingSvc: accountingService, BudgetsSvc: budgetsService,
		ProviderSvc: providerService, ModelInfoSvc: modelInfoService,
		VirtualSvc: virtualService, BlobStore: blobStore, MaxUploadBytes: configService.MaxUploadBytes, Logger: logger,
	})
	networkService.SetPeerHandler(httpapi.BuildPeerMux(apiV1))

	// Both listeners mount the same route tables; the source in the
	// request context selects authenticated vs bypass behavior.
	publicMux := httpapi.BuildPublicMux(apiV1, dashboardHandler, http.HandlerFunc(networkService.HandleLink))
	if err := verifySPAMux(publicMux, applicationConfig.DevUIRedirect); err != nil {
		return nil, err
	}
	privateMux := httpapi.BuildPrivateMux(apiV1, dashboardHandler)
	// A development build has no release version. Only the loopback
	// admin listener serves pprof.
	if developmentBuild(applicationConfig.Version) {
		httpapi.RegisterProfiler(privateMux)
	}
	publicHandler := securityHeadersMiddleware(requestsource.Middleware(requestsource.RequestSourcePublic)(
		requestLogger(logger, publicMux)))
	privateHandler := loopbackHostMiddleware(applicationConfig.AdminAddr, logger)(
		requestsource.Middleware(requestsource.RequestSourcePrivate)(
			requestLogger(logger, privateMux)))

	// No WriteTimeout: streams legitimately run for minutes. The header and
	// idle bounds stop slow-header and idle-connection exhaustion.
	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           publicHandler,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
	var adminServer *http.Server
	if applicationConfig.AdminAddr != "" {
		adminServer = &http.Server{
			Addr:              applicationConfig.AdminAddr,
			Handler:           privateHandler,
			ReadHeaderTimeout: serverReadHeaderTimeout,
			IdleTimeout:       serverIdleTimeout,
		}
	}

	cleanupOnError = false
	return &Server{
		applicationConfig:  applicationConfig,
		sqliteDatabase:     sqliteDatabase,
		sqlitePath:         sqlitePath,
		logger:             logger,
		httpServer:         httpServer,
		adminServer:        adminServer,
		maintenanceService: maintenanceService,
		metricsService:     metricsService,
		meterService:       meterService,
		budgetsService:     budgetsService,
		performanceService: performanceService,
		proxyService:       proxyService,
		blobStore:          blobStore,
		luaService:         luaService,
		modelInfoService:   modelInfoService,
		eventsService:      eventsService,
		dockerService:      dockerService,
		networkService:     networkService,
		datasets:           []interface{ Start(ctx context.Context) }{rankingService, pricingService, exchangeRatesService},
	}, nil
}

// spaProbeRecorder captures one synthetic SPA response without the
// httptest dependency.
type spaProbeRecorder struct {
	header http.Header
	body   []byte
	status int
}

func (r *spaProbeRecorder) Header() http.Header { return r.header }

func (r *spaProbeRecorder) Write(body []byte) (int, error) {
	r.body = append(r.body, body...)
	return len(body), nil
}

func (r *spaProbeRecorder) WriteHeader(status int) { r.status = status }

// verifySPAMux fails startup when the embedded SPA serves an empty page.
// RegisterSPA discards embed-FS errors internally; probing "/" turns a
// silent empty page into a loud startup error. Dev redirect mode skips
// the check: Vite serves the SPA there.
func verifySPAMux(mux *http.ServeMux, devRedirect string) error {
	if devRedirect != "" {
		return nil
	}
	request, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		return fmt.Errorf("build SPA probe request: %w", err)
	}
	recorder := &spaProbeRecorder{header: make(http.Header), status: http.StatusOK}
	mux.ServeHTTP(recorder, request)
	status := recorder.status
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK {
		return fmt.Errorf("serve embedded SPA: unexpected status %d", status)
	}
	if len(recorder.body) == 0 {
		return fmt.Errorf("serve embedded SPA: empty body")
	}
	return nil
}

// serverReadHeaderTimeout bounds reading request headers on both listeners.
const serverReadHeaderTimeout = 10 * time.Second

// serverIdleTimeout closes keep-alive connections idle this long.
const serverIdleTimeout = 2 * time.Minute

// startupRefreshTimeout bounds the startup jobs and plugin initializers: a
// pathological slow upstream must delay the maintenance loop, never block
// it. The ticker retries whatever was skipped.
const startupRefreshTimeout = 30 * time.Second

// shutdownLifecycleTimeout bounds plugin deinitialize hooks on exit:
// shutdown proceeds when the gate expires, regardless of hook outcomes.
const shutdownLifecycleTimeout = 30 * time.Second

// shutdownContainerTimeout bounds stopping plugin containers on exit.
const shutdownContainerTimeout = 20 * time.Second

// shutdownListenerTimeout bounds both listener shutdowns on exit: open
// streams must delay shutdown, never block it. In-flight requests keep
// their connections until the process exits.
const shutdownListenerTimeout = 10 * time.Second

// eventsDrainTimeout bounds the events queue drain on exit: shutdown
// proceeds when the gate expires, regardless of remaining queue depth.
const eventsDrainTimeout = 5 * time.Second

// runShutdownHooks runs deinitialize with reason shutdown for every plugin
// type that declares it. Failures log; shutdown always proceeds.
func (s *Server) runShutdownHooks() {
	if s.luaService == nil {
		return
	}
	gate, cancel := context.WithTimeout(context.Background(), shutdownLifecycleTimeout)
	defer cancel()
	if err := s.luaService.RunShutdownDeinitializers(gate); err != nil && s.logger != nil {
		s.logger.Warn("Plugin shutdown hooks fail", "error", err)
	}
}

// stopContainers stops every plugin container after the plugin hooks ran.
// Failures log; shutdown always proceeds.
func (s *Server) stopContainers() {
	if s.dockerService == nil {
		return
	}
	gate, cancel := context.WithTimeout(context.Background(), shutdownContainerTimeout)
	defer cancel()
	if err := s.dockerService.StopAll(gate); err != nil && s.logger != nil {
		s.logger.Warn("Plugin containers not stopped", "subsystem", "docker", "error", err)
	}
	s.dockerService.Close()
}

// shutdownListeners stops both listeners, waiting for in-flight requests
// only until the timeout expires. A nil admin server stops nothing.
func shutdownListeners(publicServer *http.Server, adminServer *http.Server, logger *slog.Logger, timeout time.Duration) {
	gate, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := publicServer.Shutdown(gate); err != nil && logger != nil {
		logger.Warn("Public server shutdown fails", "source", "public", "error", err)
	}
	if adminServer != nil {
		if err := adminServer.Shutdown(gate); err != nil && logger != nil {
			logger.Warn("Admin server shutdown fails", "source", "admin", "error", err)
		}
	}
}

// runStartup brings the plugins up while the listeners already serve, so
// the dashboard never waits for Docker or a plugin. It resumes the Docker
// connection first: plugin initializers may need the daemon, and a WSL
// daemon needs its distro running. Startup jobs and initializers share one
// gate; slow hooks cancel with it. A plugin's initializers run in its
// lifecycle order, so its handlers' Docker calls wait for them. The
// maintenance loop and the Docker sweep start after them.
func (s *Server) runStartup(ctx context.Context) {
	// Network links need no plugin: they come up first, so peers reach this
	// node while slow plugin initializers still run.
	if err := s.networkService.Start(ctx); err != nil && s.logger != nil {
		s.logger.Error("Network start fails", "error", err)
	}
	if err := s.dockerService.ResumeConnection(ctx); err != nil && s.logger != nil {
		s.logger.Warn("Docker connection not resumed", "subsystem", "docker", "error", err)
	}
	gate, cancel := context.WithTimeout(ctx, startupRefreshTimeout)
	defer cancel()
	s.maintenanceService.RunStartupRefresh(gate)
	if err := s.luaService.RunStartupInitializers(gate); err != nil && s.logger != nil {
		s.logger.Warn("Plugin startup initializers fail", "error", err)
	} else if s.logger != nil {
		s.logger.Debug("Plugin startup initializers complete")
	}
	if ctx.Err() != nil {
		return
	}
	s.maintenanceService.Start(ctx)
	s.dockerService.RunBackground(ctx)
}

// Run starts the background services and blocks on the HTTP servers.
// onListening, when set, runs once after every listener is bound.
func (s *Server) Run(ctx context.Context, onListening func()) error {
	// servicesCtx bounds every background writer: startup plugin work,
	// maintenance jobs, proxy flush loop and events pruning. Cancelling it
	// first in graceful stops all writers before the databases vacuum in
	// Close, including on the admin-shutdown path where the caller's ctx is
	// not done.
	servicesCtx, cancelServices := context.WithCancel(ctx)
	defer cancelServices()
	s.proxyService.Start(servicesCtx)
	s.logger.Debug("Proxy service starts")
	s.budgetsService.Start(servicesCtx)
	for _, dataset := range s.datasets {
		dataset.Start(servicesCtx)
	}
	if s.eventsService != nil {
		s.eventsService.Start(servicesCtx)
		s.logger.Debug("Events service starts")
	}
	// Model caches persist in SQLite; warm the missing ones in the background
	// so first clicks never wait on upstream discovery.
	warmDone := make(chan struct{})
	go func() {
		defer close(warmDone)
		if s.modelInfoService == nil {
			return
		}
		s.logger.Debug("Model cache warmup starts")
		s.modelInfoService.WarmMissing(servicesCtx)
	}()
	startupDone := make(chan struct{})
	go func() {
		defer close(startupDone)
		s.runStartup(servicesCtx)
	}()
	startFields := []any{"endpoint", s.applicationConfig.Addr, "database", s.sqlitePath, "cache", s.applicationConfig.CachePath, "events", s.applicationConfig.EventsPath}
	if s.applicationConfig.AdminAddr != "" {
		s.logger.Warn("Admin listener runs without authentication", "endpoint", s.applicationConfig.AdminAddr, "detail", "loopback only")
		startFields = append(startFields, "admin_endpoint", s.applicationConfig.AdminAddr)
	}
	s.logger.Info("Server starts", startFields...)

	// serve binds the listener synchronously, so a successful return means
	// the port accepts connections, then serves in the background. A bind
	// failure reaches the select below like a serve failure.
	errorChannel := make(chan error, 2)
	serve := func(server *http.Server, name string) bool {
		if server == nil {
			return true
		}
		address := server.Addr
		if address == "" {
			address = ":http"
		}
		listener, err := net.Listen("tcp", address)
		if err != nil {
			errorChannel <- fmt.Errorf("%s server: %w", name, err)
			return false
		}
		go func() {
			if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
				errorChannel <- fmt.Errorf("%s server: %w", name, err)
			}
		}()
		return true
	}
	publicListening := serve(s.httpServer, "http")
	adminListening := serve(s.adminServer, "admin")
	if publicListening && adminListening && onListening != nil {
		onListening()
	}

	shutdown := func() {
		shutdownListeners(s.httpServer, s.adminServer, s.logger, shutdownListenerTimeout)
	}
	// graceful runs the single shutdown path: background writers stop (and
	// the startup plugin work with them), plugin hooks, plugin containers
	// stop, metrics flush, then both listeners. Listener shutdown
	// waits for in-flight requests only until its timeout expires, so the
	// admin shutdown response is always delivered first. The events queue
	// drains after the listeners stop so the final lines persist before
	// Close vacuums.
	graceful := func() {
		cancelServices()
		<-startupDone
		<-warmDone
		s.networkService.Stop()
		s.runShutdownHooks()
		s.performanceService.Stop()
		s.stopContainers()
		s.metricsService.Stop()
		s.meterService.Stop()
		shutdown()
		if s.blobStore != nil {
			s.blobStore.Close()
		}
		if handler, ok := s.logger.Handler().(*logging.EventsHandler); ok {
			if !handler.Drain(eventsDrainTimeout) && s.logger != nil {
				s.logger.Warn("Events drain times out", "wait", eventsDrainTimeout)
			}
			handler.Close()
		}
	}
	select {
	case <-ctx.Done():
		s.logger.Info("Server shuts down gracefully", "source", "signal")
		graceful()
		return nil
	case err := <-errorChannel:
		s.logger.Error("HTTP server fails", "error", err)
		graceful()
		return fmt.Errorf("http server: %w", err)
	}
}

// Close releases the SQLite handles, vacuuming each file after
// checkpointing its write-ahead log. Call after Run returns.
func (s *Server) Close() error {
	return s.sqliteDatabase.Close()
}

// EventsService exposes the events service for logger wiring.
func (s *Server) EventsService() *events.Service {
	if s == nil {
		return nil
	}
	return s.eventsService
}

// developmentBuild reports whether version is a development stamp.
// Lifecycle treats any value that is not a release version as development.
func developmentBuild(buildVersion string) bool {
	_, err := version.Parse(buildVersion)
	return err != nil
}
