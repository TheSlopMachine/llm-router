package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type routerClient struct {
	adminURL string
	http     *http.Client
}

func newRouterClient(adminURL string) *routerClient {
	return &routerClient{
		adminURL: strings.TrimSuffix(adminURL, "/"),
		http:     &http.Client{Timeout: 30 * time.Second},
	}
}

type providerInfo struct {
	ID      string `json:"id"`
	TypeKey string `json:"type_key"`
	Name    string `json:"name"`
}

type modelReasoningInfo struct {
	SupportedEfforts []string `json:"supported_efforts"`
	DefaultEnabled   *bool    `json:"default_enabled"`
	MaxBudgetTokens  int64    `json:"max_budget_tokens"`
}

type modelInfo struct {
	Name                string              `json:"name"`
	DisplayName         string              `json:"display_name"`
	ContextWindow       int64               `json:"context_window"`
	MaxTokens           int64               `json:"max_tokens"`
	Capabilities        []string            `json:"capabilities"`
	InputModalities     []string            `json:"input_modalities"`
	SupportedParameters []string            `json:"supported_parameters"`
	Reasoning           *modelReasoningInfo `json:"reasoning"`
	Endpoints           []string            `json:"endpoints"`
	Streaming           *bool               `json:"streaming"`
	MaxMessages         int64               `json:"max_messages"`
	Disabled            bool                `json:"disabled"`
	Rank                float64             `json:"rank"`
}

func (m modelInfo) servesChat() bool {
	if len(m.Endpoints) == 0 {
		return true
	}
	return slices.Contains(m.Endpoints, "chat/completions")
}

func (m modelInfo) supportsTools() bool {
	return slices.Contains(m.Capabilities, "tools")
}

func (m modelInfo) supportsVision() bool {
	return slices.Contains(m.Capabilities, "vision") || slices.Contains(m.InputModalities, "image")
}

func (m modelInfo) supportsReasoning() bool {
	return slices.Contains(m.Capabilities, "reasoning") ||
		(m.Reasoning != nil && (len(m.Reasoning.SupportedEfforts) > 0 || m.Reasoning.MaxBudgetTokens > 0))
}

func (m modelInfo) supportsReasoningEffort() bool {
	return m.Reasoning != nil && len(m.Reasoning.SupportedEfforts) > 0
}

type resolvedTarget struct {
	Target      pluginTarget
	ProviderID  string
	TypeKey     string
	ModelID     string
	Model       modelInfo
	IsVirtual   bool
	Skipped     bool
	SkipReason  string
	LookupError string
}

type routerDockerConnection struct {
	Endpoint          string `json:"endpoint"`
	HasTLSCA          bool   `json:"has_tls_ca"`
	HasTLSCertificate bool   `json:"has_tls_certificate"`
	HasTLSKey         bool   `json:"has_tls_key"`
	HasSSHPrivateKey  bool   `json:"has_ssh_private_key"`
}

type routerEventKey struct {
	Key   string  `json:"key"`
	Value *string `json:"value"`
}

type routerEvent struct {
	ID        int64            `json:"id"`
	Timestamp string           `json:"timestamp"`
	Severity  int              `json:"severity"`
	Message   string           `json:"message"`
	Keys      []routerEventKey `json:"keys"`
}

func (e routerEvent) keyMap() map[string]string {
	values := make(map[string]string, len(e.Keys))
	for _, pair := range e.Keys {
		if pair.Value != nil {
			values[pair.Key] = *pair.Value
		}
	}
	return values
}

type ephemeralToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func (c *routerClient) doJSON(ctx context.Context, method, path string, body any, output any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.adminURL+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%s %s: http %d: %s", method, path, response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if output == nil {
		return nil
	}
	if err := json.Unmarshal(raw, output); err != nil {
		return fmt.Errorf("%s %s: decode: %w", method, path, err)
	}
	return nil
}

func (c *routerClient) checkReady(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodGet, "/api/llm-router/status", nil, nil)
}

func (c *routerClient) dockerConnection(ctx context.Context) (routerDockerConnection, error) {
	var connection routerDockerConnection
	err := c.doJSON(ctx, http.MethodGet, "/api/llm-router/dashboard/docker/connection", nil, &connection)
	return connection, err
}

func (c *routerClient) listProviders(ctx context.Context) ([]providerInfo, error) {
	var providers []providerInfo
	err := c.doJSON(ctx, http.MethodGet, "/api/llm-router/dashboard/providers", nil, &providers)
	return providers, err
}

func (c *routerClient) listModels(ctx context.Context, providerID string) ([]modelInfo, error) {
	var models []modelInfo
	err := c.doJSON(ctx, http.MethodGet, "/api/llm-router/dashboard/providers/"+url.PathEscape(providerID)+"/models", nil, &models)
	return models, err
}

func (c *routerClient) resolveTarget(ctx context.Context, providers []providerInfo, target pluginTarget, modelPick string) resolvedTarget {
	if target.Provider == "virtual" {
		if target.Model == "" {
			return resolvedTarget{Target: target, LookupError: "virtual target requires virtual/<id>"}
		}
		return resolvedTarget{
			Target:     target,
			ProviderID: "virtual",
			TypeKey:    "virtual",
			ModelID:    "virtual/" + target.Model,
			IsVirtual:  true,
			Model: modelInfo{
				Name:            target.Model,
				Capabilities:    []string{"tools"},
				InputModalities: []string{"text"},
			},
		}
	}

	var provider *providerInfo
	for i := range providers {
		if providers[i].ID == target.Provider {
			provider = &providers[i]
			break
		}
	}
	if provider == nil {
		for i := range providers {
			if providers[i].TypeKey == target.Provider {
				provider = &providers[i]
				break
			}
		}
	}
	if provider == nil {
		return resolvedTarget{
			Target:      target,
			LookupError: fmt.Sprintf("provider %q is not installed on the running router", target.Provider),
		}
	}

	models, err := c.listModels(ctx, provider.ID)
	if err != nil {
		return resolvedTarget{
			Target:      target,
			ProviderID:  provider.ID,
			TypeKey:     provider.TypeKey,
			LookupError: fmt.Sprintf("list models for %s: %v", provider.ID, err),
		}
	}

	if target.Model != "" {
		for _, model := range models {
			if model.Name == target.Model {
				return resolvedTarget{
					Target:     target,
					ProviderID: provider.ID,
					TypeKey:    provider.TypeKey,
					ModelID:    provider.ID + "/" + model.Name,
					Model:      model,
				}
			}
		}
		// Keep explicit model IDs even if the provider list omits them so the
		// matrix can capture the router's real rejection behavior.
		return resolvedTarget{
			Target:     target,
			ProviderID: provider.ID,
			TypeKey:    provider.TypeKey,
			ModelID:    provider.ID + "/" + target.Model,
			Model:      modelInfo{Name: target.Model, Endpoints: []string{"chat/completions"}},
		}
	}

	selected, ok := selectModel(models, modelPick)
	if !ok {
		return resolvedTarget{
			Target:     target,
			ProviderID: provider.ID,
			TypeKey:    provider.TypeKey,
			Skipped:    true,
			SkipReason: "no enabled chat model found on provider",
		}
	}
	return resolvedTarget{
		Target:     target,
		ProviderID: provider.ID,
		TypeKey:    provider.TypeKey,
		ModelID:    provider.ID + "/" + selected.Name,
		Model:      selected,
	}
}

func selectModel(models []modelInfo, pick string) (modelInfo, bool) {
	var candidates []modelInfo
	for _, model := range models {
		if model.Disabled || !model.servesChat() || model.MaxMessages > 0 {
			continue
		}
		candidates = append(candidates, model)
	}
	if len(candidates) == 0 {
		return modelInfo{}, false
	}

	if pick == "cheapest" {
		// Dashboard sorts best models first, so iterate from the end.
		slices.Reverse(candidates)
		for _, model := range candidates {
			if model.supportsTools() && model.supportsVision() {
				return model, true
			}
		}
		for _, model := range candidates {
			if model.supportsTools() {
				return model, true
			}
		}
		return candidates[0], true
	}

	score := func(model modelInfo) int {
		switch {
		case model.supportsTools() && model.supportsVision():
			return 0
		case model.supportsTools():
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		si, sj := score(candidates[i]), score(candidates[j])
		if si != sj {
			return si < sj
		}
		ri, rj := candidates[i].Rank, candidates[j].Rank
		if ri == 0 {
			ri = 1 << 30
		}
		if rj == 0 {
			rj = 1 << 30
		}
		if ri != rj {
			return ri < rj
		}
		return candidates[i].Name < candidates[j].Name
	})
	return candidates[0], true
}

func (c *routerClient) createToken(ctx context.Context, name string, rules map[string]any) (ephemeralToken, func(), error) {
	var created ephemeralToken
	if err := c.doJSON(ctx, http.MethodPost, "/api/llm-router/dashboard/tokens", map[string]any{
		"name":  name,
		"rules": rules,
	}, &created); err != nil {
		return ephemeralToken{}, func() {}, err
	}
	if created.ID == "" || created.Token == "" {
		return ephemeralToken{}, func() {}, fmt.Errorf("created token missing id or secret")
	}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.doJSON(cleanupCtx, http.MethodDelete, "/api/llm-router/dashboard/tokens/"+url.PathEscape(created.ID), nil, nil)
	}
	return created, cleanup, nil
}

func (c *routerClient) createVirtualModel(ctx context.Context, name string, members []string) (string, func(), error) {
	_ = c.doJSON(ctx, http.MethodDelete, "/api/llm-router/dashboard/virtual-models/"+url.PathEscape(name), nil, nil)
	entries := make([]map[string]any, 0, len(members))
	for _, member := range members {
		entries = append(entries, map[string]any{"model_id": member})
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/llm-router/dashboard/virtual-models", map[string]any{
		"name":   name,
		"models": entries,
	}, &created); err != nil {
		return "", func() {}, err
	}
	if created.ID == "" {
		return "", func() {}, fmt.Errorf("created virtual model missing id")
	}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.doJSON(cleanupCtx, http.MethodDelete, "/api/llm-router/dashboard/virtual-models/"+url.PathEscape(created.ID), nil, nil)
	}
	return created.ID, cleanup, nil
}

func (c *routerClient) fetchEvents(ctx context.Context, filters map[string]string, start time.Time, minSeverity, limit int) ([]routerEvent, error) {
	query := url.Values{}
	for key, value := range filters {
		query.Set("filter."+key, value)
	}
	if !start.IsZero() {
		query.Set("start", start.UTC().Format(time.RFC3339))
	}
	if minSeverity > 0 {
		query.Set("severity", strconv.Itoa(minSeverity))
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var events []routerEvent
	if err := c.doJSON(ctx, http.MethodGet, "/api/events?"+query.Encode(), nil, &events); err != nil {
		return nil, err
	}
	return events, nil
}
