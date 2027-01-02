package server

import (
	"context"
	"log/slog"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/proxypool"
)

type dockerRoutePolicyProvider struct {
	luaService      *luaplugin.Service
	providerService *provider.GormService
	proxyService    *proxypool.Service
}

func (p *dockerRoutePolicyProvider) RouteModes(ctx context.Context, pluginID string) (map[string]string, string, error) {
	routes := map[string]string{}
	defaultRoute := ""
	rec, err := p.luaService.GetSQLite(ctx, pluginID)
	if err != nil {
		return routes, defaultRoute, err
	}
	for _, typeKey := range rec.TypeKeys() {
		instances, err := p.providerService.GetByType(ctx, typeKey)
		if err != nil {
			continue
		}
		for _, inst := range instances {
			direct, err := p.proxyService.IsProviderDirect(ctx, inst.ID)
			if err != nil {
				continue
			}
			if direct {
				routes[inst.ID] = "direct"
			} else {
				routes[inst.ID] = "proxy"
			}
			if defaultRoute == "" {
				defaultRoute = inst.ID
			}
		}
	}
	return routes, defaultRoute, nil
}

// startupCleanup removes provider and credential rows that can never
// route. Fresh databases hold none; the pass logs failures and never fails
// startup. It runs after every Go adapter is registered.
func startupCleanup(logger *slog.Logger, credentialService *credential.GormService, providerService *provider.GormService) {
	ctx := context.Background()
	if deleted, err := providerService.DeleteWithoutBackend(ctx); err != nil {
		logger.Error("Provider cleanup fails", "count", len(deleted), "error", err)
	} else if len(deleted) > 0 {
		logger.Info("Providers without backend deleted", "count", len(deleted))
	}
	// Virtual models resolve from the model name and need no credentials;
	// rows left over from the credential-bound era are dead weight.
	for _, key := range []string{"agents", provider.TypeVirtual} {
		if count, err := credentialService.DeleteByProvider(ctx, key); err != nil {
			logger.Warn("Virtual credential cleanup fails", "provider_id", key, "error", err)
		} else if count > 0 {
			logger.Info("Virtual credential cleanup completes", "provider_id", key, "count", count)
		} else {
			logger.Debug("Virtual credential cleanup finds no rows", "provider_id", key)
		}
	}
}

// wireInvalidation refreshes cached model lists, model checks, and meter
// states when providers, credentials, or plugins change.
func wireInvalidation(logger *slog.Logger, providerService *provider.GormService, credentialService *credential.GormService, modelInfoService *modelinfo.GormService, luaService *luaplugin.Service, proxyService *proxypool.Service, dockerService *dockerhost.Service, meterService *meters.Service, genericAdapter *generic.Adapter) {
	ctx := context.Background()
	reevaluateMeters := func(providerID string) {
		if err := meterService.Reevaluate(ctx, providerID); err != nil {
			logger.Warn("Meter update fails", "subsystem", "meters", "provider_id", providerID, "error", err)
		}
	}
	credentialService.SetOnDeleted(func(credentialIDs []string) {
		if err := meterService.ForgetCredentials(ctx, credentialIDs); err != nil {
			logger.Warn("Meter cleanup fails", "subsystem", "meters", "count", len(credentialIDs), "error", err)
		}
		if err := modelInfoService.ForgetModelChecksForCredentials(ctx, credentialIDs); err != nil {
			logger.Warn("Model check cleanup fails", "count", len(credentialIDs), "error", err)
		}
		if err := luaService.ForgetCredentials(ctx, credentialIDs); err != nil {
			logger.Warn("Plugin catalog credential cleanup fails", "subsystem", "plugins", "count", len(credentialIDs), "error", err)
		}
	})
	luaService.SetOnCredentialsReset(func(callCtx context.Context, providerID string, credentialIDs []string, perCredential bool) {
		if len(credentialIDs) > 0 {
			if err := modelInfoService.ForgetModelChecksForCredentials(callCtx, credentialIDs); err != nil {
				logger.Warn("Model check cleanup fails", "provider_id", providerID, "count", len(credentialIDs), "error", err)
			}
		}
		if perCredential {
			if err := modelInfoService.InvalidateProvider(callCtx, providerID); err != nil {
				logger.Warn("Model cache invalidate fails", "provider_id", providerID, "error", err)
			}
		}
	})
	invalidate := func(change provider.Change) {
		if change.Deleted {
			if err := meterService.ForgetProvider(ctx, change.ProviderID); err != nil {
				logger.Warn("Meter cleanup fails", "subsystem", "meters", "provider_id", change.ProviderID, "error", err)
			}
			if err := modelInfoService.ForgetModelChecksForProvider(ctx, change.ProviderID); err != nil {
				logger.Warn("Model check cleanup fails", "provider_id", change.ProviderID, "error", err)
			}
			if err := luaService.ForgetProvider(ctx, change.ProviderID); err != nil {
				logger.Warn("Plugin catalog cleanup fails", "subsystem", "plugins", "provider_id", change.ProviderID, "error", err)
			}
			if genericAdapter != nil {
				genericAdapter.ForgetProvider(change.ProviderID)
			}
			if proxyService != nil {
				proxyService.ForgetProvider(change.ProviderID)
			}
		} else {
			reevaluateMeters(change.ProviderID)
		}
		if change.DiscoveryChanged {
			_ = modelInfoService.InvalidateProvider(ctx, change.ProviderID)
		}
		if proxyService != nil {
			proxyService.InvalidateProviderPolicy(change.ProviderID)
		}
		if dockerService != nil {
			dockerService.NotifyPolicyChanged("")
		}
	}
	providerService.SetOnChanged(invalidate)
	if proxyService != nil && dockerService != nil {
		proxyService.SetOnPolicyChanged(func() {
			dockerService.NotifyPolicyChanged("")
		})
	}
	luaService.SetOnChanged(func(typeKey string) {
		if proxyService != nil {
			_ = proxyService.RequestIngest()
		}
		// Runtime plugin changes (install/update/enable) must
		// create default provider rows, previously seeded at startup.
		if err := providerService.SyncDefaultProviders(ctx); err != nil {
			logger.Warn("Default provider sync fails", "plugin_id", typeKey, "error", err)
		} else {
			logger.Debug("Default provider sync completes", "plugin_id", typeKey)
		}
		providers, err := providerService.GetByType(ctx, typeKey)
		if err != nil {
			logger.Warn("Provider lookup fails", "plugin_id", typeKey, "error", err)
			return
		}
		for _, providerInstance := range providers {
			reevaluateMeters(providerInstance.ID)
			if autoSync, _ := providerInstance.Config[provider.ModelsAutoSyncKey].(bool); autoSync {
				_ = modelInfoService.InvalidateProvider(ctx, providerInstance.ID)
			}
			if proxyService != nil {
				proxyService.InvalidateProviderPolicy(providerInstance.ID)
			}
		}
		if dockerService != nil {
			dockerService.NotifyPolicyChanged("")
		}
	})
}
