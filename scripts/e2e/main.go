package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

func main() {
	testConfiguration, err := loadConfig()
	if err != nil {
		shared.Failf("%v", err)
	}
	client := newHTTPClient(testConfiguration.timeout)
	requireRunningStack(client, testConfiguration)
	if err := waitReady(testConfiguration); err != nil {
		shared.Failf("%v", err)
	}
	runStartedAt := time.Now().UTC().Add(-2 * time.Second)
	cleanupStaleVirtualModels(client, testConfiguration)

	report := &report{}
	type provisionedPlugin struct {
		pluginType  string
		providerID  string
		credentials []credentialCandidate
		models      []modelView
		cleanup     func()
	}

	var provisioned []provisionedPlugin
	sampleModel := ""
	for _, pluginType := range testConfiguration.plugins {
		providerID, credentials, cleanup, err := provision(client, testConfiguration, pluginType)
		if err != nil {
			cleanup()
			if errors.Is(err, errNoCredential) {
				report.add(pluginType, "-", "-", statusSkip, "no credential in db", 0)
				continue
			}
			if errors.Is(err, errNoProvider) {
				report.add(pluginType, "-", "-", statusSkip, "no provider instance after install", 0)
				continue
			}
			report.add(pluginType, "-", "-", statusFail, fmt.Sprintf("provision: %v", err), 0)
			continue
		}
		models, err := listModels(client, testConfiguration, providerID)
		if err != nil {
			cleanup()
			report.add(pluginType, "-", "-", statusFail, fmt.Sprintf("models: %v", err), 0)
			continue
		}
		if len(models) == 0 {
			cleanup()
			report.add(pluginType, "-", "-", statusFail, "no models listed", 0)
			continue
		}
		if sampleModel == "" {
			for _, view := range models {
				if !view.Disabled && view.serves("chat/completions") {
					sampleModel = providerID + "/" + view.Name
					break
				}
			}
		}
		provisioned = append(provisioned, provisionedPlugin{
			pluginType:  pluginType,
			providerID:  providerID,
			credentials: credentials,
			models:      models,
			cleanup:     cleanup,
		})
	}
	defer func() {
		for i := len(provisioned) - 1; i >= 0; i-- {
			provisioned[i].cleanup()
		}
	}()

	runAuthAndModelSuites(client, testConfiguration, report, sampleModel)

	for _, item := range provisioned {
		pool := newModelPool(item.pluginType, item.providerID, item.models, report)
		runPluginEndpoints(client, testConfiguration, report, pool, item.pluginType, item.providerID, item.credentials, item.models)
		runPluginScenarios(client, testConfiguration, pool)
	}

	if err := checkRunPluginEvents(client, testConfiguration.adminURL, runStartedAt); err != nil {
		report.add("router", "-", "event-log-faults", statusFail, err.Error(), 0)
	}

	report.print()
	if report.failed() {
		os.Exit(1)
	}
	shared.OKf("e2e clean")
}
