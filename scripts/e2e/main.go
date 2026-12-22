package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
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

	runReport := &report{}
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
				runReport.add(pluginType, "-", "-", statusSkip, "no credential in db", 0)
				continue
			}
			if errors.Is(err, errNoProvider) {
				runReport.add(pluginType, "-", "-", statusSkip, "no provider instance after install", 0)
				continue
			}
			runReport.add(pluginType, "-", "-", statusFail, fmt.Sprintf("provision: %v", err), 0)
			continue
		}
		models, err := listModels(client, testConfiguration, providerID)
		if err != nil {
			cleanup()
			runReport.add(pluginType, "-", "-", statusFail, fmt.Sprintf("models: %v", err), 0)
			continue
		}
		if len(models) == 0 {
			cleanup()
			runReport.add(pluginType, "-", "-", statusFail, "no models listed", 0)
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

	runAuthAndModelSuites(client, testConfiguration, runReport, sampleModel)

	// Plugins run in parallel; each plugin's checks run one after another,
	// so no upstream sees more than one request from the suite at a time.
	pluginReports := make([]*report, len(provisioned))
	var group sync.WaitGroup
	for index, item := range provisioned {
		group.Add(1)
		go func() {
			defer group.Done()
			started := time.Now()
			pluginReport := &report{}
			pluginClient := client.scoped()
			pluginConfiguration := testConfiguration
			pluginConfiguration.virtualModelName = testConfiguration.virtualModelName + "-" + item.pluginType
			pool := newModelPool(item.pluginType, item.providerID, item.models, pluginReport, pluginClient, testConfiguration.timeout)
			runPluginEndpoints(pluginClient, pluginConfiguration, pluginReport, pool, item.pluginType, item.providerID, item.credentials, item.models)
			runPluginScenarios(pluginClient, pluginConfiguration, pool)
			runUsageSuite(pluginClient, pluginConfiguration, pluginReport, item.pluginType, item.providerID)
			pluginReports[index] = pluginReport
			shared.Stepf("%s finished in %s", item.pluginType, time.Since(started).Round(time.Second))
		}()
	}
	group.Wait()
	for _, pluginReport := range pluginReports {
		runReport.merge(pluginReport)
	}

	if err := checkRunPluginEvents(client, testConfiguration.adminURL, runStartedAt); err != nil {
		runReport.add("router", "-", "event-log-faults", statusFail, err.Error(), 0)
	}

	runReport.print()
	if runReport.failed() {
		os.Exit(1)
	}
	shared.OKf("e2e clean")
}
