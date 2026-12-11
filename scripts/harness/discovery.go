package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

// harnessMockType is the plugin type key of the mock plugin uploaded by CI.
const harnessMockType = "harness-mock"

var httpClient = &http.Client{Timeout: 60 * time.Second}

// requestJSON performs one JSON request against the admin listener. A nil
// output discards the body; a non-2xx status becomes an error with the body.
func requestJSON(method, url string, body any, output any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%s %s: http %d: %s", method, url, response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if output == nil {
		return nil
	}
	if err := json.Unmarshal(raw, output); err != nil {
		return fmt.Errorf("%s %s: decode: %w", method, url, err)
	}
	return nil
}

// discoverTarget finds the harness-mock provider instance and checks that the
// harness's model is declared and enabled, so a missing model fails the run
// before any harness starts.
func discoverTarget(base, bareModel string) (routerTarget, error) {
	var providers []struct {
		ID      string `json:"id"`
		TypeKey string `json:"type_key"`
	}
	if err := requestJSON("GET", base+"/api/llm-router/dashboard/providers", nil, &providers); err != nil {
		return routerTarget{}, err
	}
	providerID := ""
	for _, provider := range providers {
		if provider.TypeKey == harnessMockType {
			providerID = provider.ID
			break
		}
	}
	if providerID == "" {
		return routerTarget{}, fmt.Errorf("no %s provider instance: run make upload-plugins first", harnessMockType)
	}

	var models []struct {
		Name     string `json:"name"`
		Disabled bool   `json:"disabled"`
	}
	if err := requestJSON("GET", base+"/api/llm-router/dashboard/providers/"+providerID+"/models", nil, &models); err != nil {
		return routerTarget{}, err
	}
	var declared []string
	for _, model := range models {
		declared = append(declared, model.Name)
		if model.Name == bareModel && !model.Disabled {
			publicURL := shared.Getenv("HARNESS_PUBLIC_URL", "http://127.0.0.1:"+shared.DevBackendPort)
			return routerTarget{
				adminURL:     base,
				publicURL:    strings.TrimSuffix(publicURL, "/"),
				providerID:   providerID,
				bareModel:    bareModel,
				routerModel:  providerID + "/" + bareModel,
				limitedModel: providerID + "/limited",
			}, nil
		}
	}
	return routerTarget{}, fmt.Errorf("model %q is not enabled on provider %s (declared: %s)",
		bareModel, providerID, strings.Join(declared, ", "))
}

func createHarnessToken(base, name string, rules map[string]any) (id string, secret string, cleanup func(), err error) {
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	err = requestJSON("POST", base+"/api/llm-router/dashboard/tokens", map[string]any{
		"name":  name,
		"rules": rules,
	}, &created)
	if err != nil {
		return "", "", func() {}, err
	}
	if created.ID == "" || created.Token == "" {
		return "", "", func() {}, fmt.Errorf("created harness token missing id or secret")
	}
	return created.ID, created.Token, func() {
		_ = requestJSON("DELETE", base+"/api/llm-router/dashboard/tokens/"+created.ID, nil, nil)
	}, nil
}

func createHarnessVirtualModel(base, name string, members []string) (string, func(), error) {
	// Best-effort cleanup of any leftover virtual model with the same ID from an interrupted run.
	_ = requestJSON("DELETE", base+"/api/llm-router/dashboard/virtual-models/"+name, nil, nil)
	entries := make([]map[string]any, 0, len(members))
	for _, member := range members {
		entries = append(entries, map[string]any{"model_id": member})
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := requestJSON("POST", base+"/api/llm-router/dashboard/virtual-models", map[string]any{
		"name":   name,
		"models": entries,
	}, &created); err != nil {
		return "", func() {}, err
	}
	if created.ID == "" {
		return "", func() {}, fmt.Errorf("created harness virtual model missing id")
	}
	return created.ID, func() {
		_ = requestJSON("DELETE", base+"/api/llm-router/dashboard/virtual-models/"+created.ID, nil, nil)
	}, nil
}
