package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

type modelView struct {
	Name            string   `json:"name"`
	Disabled        bool     `json:"disabled"`
	Endpoints       []string `json:"endpoints"`
	Capabilities    []string `json:"capabilities"`
	InputModalities []string `json:"input_modalities"`
	Streaming       *bool    `json:"streaming"`
	MaxMessages     int64    `json:"max_messages"`
}

func (view modelView) serves(endpoint string) bool {
	if len(view.Endpoints) == 0 {
		return endpoint == "chat/completions"
	}
	for _, candidate := range view.Endpoints {
		if candidate == endpoint {
			return true
		}
	}
	return false
}

var (
	errNoCredential = errors.New("no credential in db")
	errNoProvider   = errors.New("no provider instance after install")
)

type providerRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	TypeKey string `json:"type_key"`
}

type credentialRow struct {
	ID         string `json:"id"`
	ProviderID string `json:"provider_id"`
	Label      string `json:"label"`
	Disabled   bool   `json:"disabled"`
	IsExpired  bool   `json:"is_expired"`
	UpdatedAt  string `json:"updated_at"`
}

type credentialCandidate struct {
	ID         string
	Label      string
	ProviderID string
	UpdatedAt  string
}

func requireRunningStack(client *httpClient, testConfiguration configuration) {
	probe := &http.Client{Timeout: 5 * time.Second}
	response, err := probe.Get(testConfiguration.adminURL + "/api/llm-router/status")
	if err == nil {
		response.Body.Close()
		return
	}
	shared.Failf("dev stack not answering at %s; run `make start` first", testConfiguration.adminURL)
}

func waitReady(testConfiguration configuration) error {
	return shared.WaitReady(testConfiguration.adminURL)
}

func provision(client *httpClient, testConfiguration configuration, pluginType string) (providerID string, credentials []credentialCandidate, cleanup func(), err error) {
	upload, err := pluginUpload(testConfiguration, pluginType)
	if err != nil {
		return "", nil, func() {}, err
	}
	if testConfiguration.mode == modeMock {
		preview, err := shared.PreviewPlugin(testConfiguration.adminURL, upload)
		if err != nil {
			return "", nil, func() {}, err
		}
		_, _ = client.doJSON(http.MethodDelete, testConfiguration.adminURL+"/api/llm-router/dashboard/plugins/"+url.PathEscape(preview.ID), nil, nil)
	}
	preview, installed, err := shared.InstallPlugin(testConfiguration.adminURL, upload)
	if err != nil {
		return "", nil, func() {}, err
	}
	cleanup = func() {}
	if testConfiguration.mode == modeMock && installed {
		cleanup = func() {
			if providerID != "" {
				_, _ = client.doJSON(http.MethodDelete, testConfiguration.adminURL+"/api/llm-router/dashboard/providers/"+url.PathEscape(providerID)+"/purge", nil, nil)
			}
			_, _ = client.doJSON(http.MethodDelete, testConfiguration.adminURL+"/api/llm-router/dashboard/plugins/"+url.PathEscape(preview.ID), nil, nil)
		}
	}
	providerID, err = findProvider(client, testConfiguration, pluginType)
	if err != nil {
		return "", nil, cleanup, err
	}
	enabled, err := credentialsEnabled(client, testConfiguration, providerID)
	if err != nil {
		return "", nil, cleanup, err
	}
	if !enabled {
		return providerID, nil, cleanup, nil
	}
	credentials, err = listUsableCredentials(client, testConfiguration, providerID)
	if err != nil {
		return "", nil, cleanup, err
	}
	if len(credentials) == 0 && testConfiguration.mode == modeMock {
		if addErr := addMockCredential(client, testConfiguration, providerID); addErr != nil {
			return "", nil, cleanup, addErr
		}
		credentials, err = listUsableCredentials(client, testConfiguration, providerID)
		if err != nil {
			return "", nil, cleanup, err
		}
	}
	if len(credentials) == 0 {
		return "", nil, cleanup, errNoCredential
	}
	return providerID, credentials, cleanup, nil
}

func addMockCredential(client *httpClient, testConfiguration configuration, providerID string) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		response, err := client.doJSON(http.MethodPost, testConfiguration.adminURL+"/api/llm-router/dashboard/credentials", nil, map[string]any{
			"provider_id": providerID,
			"label":       "e2e-mock-key",
			"data":        map[string]any{"api_key": "e2e-mock-secret"},
		})
		if err != nil {
			lastErr = fmt.Errorf("add mock credential: %w", err)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if err := requireOK(protocolOpenAI, response, nil); err != nil {
			lastErr = err
			if strings.Contains(err.Error(), "database is locked") {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			return err
		}
		return nil
	}
	return lastErr
}

func pluginUpload(testConfiguration configuration, pluginType string) (shared.PluginUpload, error) {
	path, ok := testConfiguration.sources[pluginType]
	if !ok {
		return shared.PluginUpload{}, fmt.Errorf("unknown plugin type %q", pluginType)
	}
	return shared.LoadPluginUpload(path)
}

func credentialsEnabled(client *httpClient, testConfiguration configuration, providerID string) (bool, error) {
	response, err := client.doJSON(http.MethodGet, testConfiguration.adminURL+"/api/llm-router/dashboard/providers/"+providerID+"/surface", nil, nil)
	if err != nil {
		return false, fmt.Errorf("provider surface: %w", err)
	}
	var surface struct {
		CredentialsEnabled bool `json:"credentials_enabled"`
	}
	if err := requireOK(protocolOpenAI, response, &surface); err != nil {
		return false, err
	}
	return surface.CredentialsEnabled, nil
}

func findProvider(client *httpClient, testConfiguration configuration, pluginType string) (string, error) {
	response, err := client.doJSON(http.MethodGet, testConfiguration.adminURL+"/api/llm-router/dashboard/providers", nil, nil)
	if err != nil {
		return "", fmt.Errorf("list providers: %w", err)
	}
	var rows []providerRow
	if err := requireOK(protocolOpenAI, response, &rows); err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.TypeKey == pluginType {
			return row.ID, nil
		}
	}
	return "", fmt.Errorf("%w for type %q", errNoProvider, pluginType)
}

// listModels returns the provider's models bottom of the list first. With
// "Sort models automatically" on the dashboard lists the best models first;
// the ones at the bottom are often cheaper, so every check tries them first.
func listModels(client *httpClient, testConfiguration configuration, providerID string) ([]modelView, error) {
	response, err := client.doJSON(http.MethodGet, testConfiguration.adminURL+"/api/llm-router/dashboard/providers/"+providerID+"/models", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list models: %w", err)
	}
	var views []modelView
	if err := requireOK(protocolOpenAI, response, &views); err != nil {
		return nil, err
	}
	slices.Reverse(views)
	return views, nil
}

func listUsableCredentials(client *httpClient, testConfiguration configuration, providerID string) ([]credentialCandidate, error) {
	response, err := client.doJSON(http.MethodGet, testConfiguration.adminURL+"/api/llm-router/dashboard/credentials", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list credentials: %w", err)
	}
	var rows []credentialRow
	if err := requireOK(protocolOpenAI, response, &rows); err != nil {
		return nil, err
	}
	var output []credentialCandidate
	for _, credential := range rows {
		if credential.ProviderID == providerID && !credential.Disabled && !credential.IsExpired {
			output = append(output, credentialCandidate{
				ID:         credential.ID,
				Label:      credential.Label,
				ProviderID: credential.ProviderID,
				UpdatedAt:  credential.UpdatedAt,
			})
		}
	}
	sort.Slice(output, func(i, j int) bool {
		if output[i].UpdatedAt != output[j].UpdatedAt {
			return output[i].UpdatedAt > output[j].UpdatedAt
		}
		return output[i].ID < output[j].ID
	})
	return output, nil
}

type routerTokenPair struct {
	id    string
	token string
}

func createEphemeralToken(client *httpClient, adminURL, name string, rules map[string]any) (routerTokenPair, func(), error) {
	response, err := client.doJSON(http.MethodPost, adminURL+"/api/llm-router/dashboard/tokens", nil, map[string]any{
		"name":  name,
		"rules": rules,
	})
	if err != nil {
		return routerTokenPair{}, func() {}, err
	}
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := requireOK(protocolOpenAI, response, &created); err != nil {
		return routerTokenPair{}, func() {}, err
	}
	if created.ID == "" || created.Token == "" {
		return routerTokenPair{}, func() {}, fmt.Errorf("created token missing id or secret")
	}
	cleanup := func() {
		_, _ = client.doJSON(http.MethodDelete, adminURL+"/api/llm-router/dashboard/tokens/"+created.ID, nil, nil)
	}
	return routerTokenPair{id: created.ID, token: created.Token}, cleanup, nil
}

func createVirtualModel(client *httpClient, adminURL, name string, members []string) (string, func(), error) {
	entries := make([]map[string]any, 0, len(members))
	for _, member := range members {
		entries = append(entries, map[string]any{"model_id": member})
	}
	response, err := client.doJSON(http.MethodPost, adminURL+"/api/llm-router/dashboard/virtual-models", nil, map[string]any{
		"name":   name,
		"models": entries,
	})
	if err != nil {
		return "", func() {}, fmt.Errorf("create virtual model: %w", err)
	}
	var virtualModel struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, response, &virtualModel); err != nil {
		return "", func() {}, err
	}
	if virtualModel.ID == "" {
		return "", func() {}, fmt.Errorf("create virtual model: empty id")
	}
	cleanup := func() {
		_, _ = client.doJSON(http.MethodDelete, adminURL+"/api/llm-router/dashboard/virtual-models/"+virtualModel.ID, nil, nil)
	}
	return virtualModel.ID, cleanup, nil
}

func cleanupStaleVirtualModels(client *httpClient, testConfiguration configuration) {
	response, err := client.doJSON(http.MethodGet, testConfiguration.adminURL+"/api/llm-router/dashboard/virtual-models", nil, nil)
	if err != nil {
		return
	}
	var virtualModels []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if requireOK(protocolOpenAI, response, &virtualModels) != nil {
		return
	}
	for _, virtualModel := range virtualModels {
		lower := strings.ToLower(virtualModel.Name)
		if virtualModel.ID == "" || (!strings.HasPrefix(lower, "e2e-vm") && !strings.HasPrefix(lower, "smoke-vm")) {
			continue
		}
		_, _ = client.doJSON(http.MethodDelete, testConfiguration.adminURL+"/api/llm-router/dashboard/virtual-models/"+virtualModel.ID, nil, nil)
	}
}
