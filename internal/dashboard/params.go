package dashboard

import (
	"fmt"
	"log/slog"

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

// Params carries every dependency of the dashboard Handler in one value,
// so adding a service touches one struct instead of every call site.
type Params struct {
	AdminSvc     *admin.GormService
	ProviderSvc  *provider.GormService
	CredSvc      *credential.GormService
	TokenSvc     *token.GormService
	ModelInfoSvc *modelinfo.GormService
	MetricsSvc   *metrics.Service
	VirtualSvc   *virtual.GormService
	RouterSvc    *router.Service
	ConfigSvc    *configsvc.Service
	LuaSvc       *luaplugin.Service
	RepoSvc      *pluginrepo.Service
	ProxySvc     *proxypool.Service
	MaintSvc     *maintenance.GormService
	EventsSvc    *events.Service
	// DockerSvc serves the Docker settings and plugin container routes.
	// Nil answers those routes with 503.
	DockerSvc *dockerhost.Service
	// PerformanceSvc serves the Performance tab. Nil answers it with 503.
	PerformanceSvc *performance.Service
	// RankingSvc reports the model ranking. Nil answers it with 503.
	RankingSvc *ranking.Service
	// PricingSvc reports the price catalog. Nil answers it with 503.
	PricingSvc *pricing.Service
	// ExchangeRatesSvc reports the exchange rates. Nil answers them with 503.
	ExchangeRatesSvc *exchangerates.Service
	// AccountingSvc records the requests of the Chat tab.
	AccountingSvc *accounting.Service
	// MetersSvc serves the provider limits. Nil answers them with 503.
	MetersSvc *meters.Service
	// BudgetsSvc serves the budgets and the spend. Nil answers them with 503.
	BudgetsSvc *budgets.Service
	// NetworkSvc serves the router network routes. Nil answers them with 503.
	NetworkSvc *network.Service
	// Updater serves the update routes. Nil answers them with 503.
	Updater Updater
	Logger  *slog.Logger
	// Version is the build version reported to authenticated status
	// requests. Empty reports an empty string.
	Version string
}

// New constructs a dashboard Handler.
func New(parameters Params) (*Handler, error) {
	if parameters.AdminSvc == nil {
		return nil, fmt.Errorf("dashboard admin service is not configured")
	}
	if parameters.ProviderSvc == nil {
		return nil, fmt.Errorf("dashboard provider service is not configured")
	}
	if parameters.CredSvc == nil {
		return nil, fmt.Errorf("dashboard credential service is not configured")
	}
	if parameters.TokenSvc == nil {
		return nil, fmt.Errorf("dashboard token service is not configured")
	}
	if parameters.ModelInfoSvc == nil {
		return nil, fmt.Errorf("dashboard model info service is not configured")
	}
	if parameters.VirtualSvc == nil {
		return nil, fmt.Errorf("dashboard virtual model service is not configured")
	}
	if parameters.EventsSvc == nil {
		return nil, fmt.Errorf("dashboard events service is not configured")
	}
	if parameters.MaintSvc == nil {
		return nil, fmt.Errorf("dashboard maintenance service is not configured")
	}
	dataDependencies := datamanagement.Dependencies{
		Providers:     parameters.ProviderSvc,
		Credentials:   parameters.CredSvc,
		Virtual:       parameters.VirtualSvc,
		Tokens:        parameters.TokenSvc,
		ModelInfo:     parameters.ModelInfoSvc,
		RouterVersion: parameters.Version,
		Logger:        parameters.Logger,
	}
	// Optional services stay nil interfaces when missing, so their sections
	// report unavailable instead of calling a nil pointer.
	if parameters.LuaSvc != nil {
		dataDependencies.Plugins = parameters.LuaSvc
	}
	if parameters.RepoSvc != nil {
		dataDependencies.Repositories = parameters.RepoSvc
	}
	if parameters.ProxySvc != nil {
		dataDependencies.Proxy = parameters.ProxySvc
	}
	if parameters.ConfigSvc != nil {
		dataDependencies.Settings = parameters.ConfigSvc
	}
	if parameters.BudgetsSvc != nil {
		dataDependencies.Budgets = parameters.BudgetsSvc
	}
	if parameters.MetricsSvc != nil {
		dataDependencies.Metrics = parameters.MetricsSvc
	}
	if parameters.EventsSvc != nil {
		dataDependencies.Events = parameters.EventsSvc
	}
	if parameters.PricingSvc != nil {
		dataDependencies.Datasets = append(dataDependencies.Datasets, parameters.PricingSvc)
	}
	if parameters.RankingSvc != nil {
		dataDependencies.Datasets = append(dataDependencies.Datasets, parameters.RankingSvc)
	}
	if parameters.ExchangeRatesSvc != nil {
		dataDependencies.Datasets = append(dataDependencies.Datasets, parameters.ExchangeRatesSvc)
	}
	dataGormService := datamanagement.NewGorm(dataDependencies)
	return &Handler{
		gormAdminService:      parameters.AdminSvc,
		gormProviderService:   parameters.ProviderSvc,
		gormCredentialService: parameters.CredSvc,
		gormTokenService:      parameters.TokenSvc,
		gormModelInfoService:  parameters.ModelInfoSvc,
		metricsService:        parameters.MetricsSvc,
		gormVirtualService:    parameters.VirtualSvc,
		routerService:         parameters.RouterSvc,
		configService:         parameters.ConfigSvc,
		luaService:            parameters.LuaSvc,
		repositoryService:     parameters.RepoSvc,
		proxyService:          parameters.ProxySvc,
		maintenanceService:    parameters.MaintSvc,
		eventsService:         parameters.EventsSvc,
		dockerService:         parameters.DockerSvc,
		performanceService:    parameters.PerformanceSvc,
		rankingService:        parameters.RankingSvc,
		pricingService:        parameters.PricingSvc,
		exchangeRatesService:  parameters.ExchangeRatesSvc,
		accountingService:     parameters.AccountingSvc,
		metersService:         parameters.MetersSvc,
		budgetsService:        parameters.BudgetsSvc,
		networkService:        parameters.NetworkSvc,
		updater:               parameters.Updater,
		dataGormService:       dataGormService,
		version:               parameters.Version,
		logger:                parameters.Logger,
		loginLimiter:          newLoginLimiter(),
	}, nil
}
