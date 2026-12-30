package luaplugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// catalogTimeout bounds one catalog call.
const catalogTimeout = 2 * time.Minute

// readCards validates a models result.
func (inv *invocation) readCards(value lua.LValue) ([]*Card, error) {
	table, ok := value.(*lua.LTable)
	if !ok {
		if value == lua.LNil {
			return nil, nil
		}
		return nil, fmt.Errorf("models must return an array of cards, got a %s", value.Type().String())
	}
	var cards []*Card
	seen := map[string]bool{}
	for i := 1; i <= table.Len(); i++ {
		card, err := inv.readCardProtected(table.RawGetInt(i), fmt.Sprintf("models[%d]", i))
		if err != nil {
			return nil, err
		}
		if seen[card.Name] {
			continue
		}
		seen[card.Name] = true
		cards = append(cards, card)
	}
	return cards, nil
}

func (inv *invocation) readCardProtected(value lua.LValue, label string) (card *Card, err error) {
	L := inv.sb.L
	function := L.NewFunction(func(L *lua.LState) int {
		card = readCard(L, value, label, false)
		return 0
	})
	L.Push(function)
	if callError := L.PCall(0, 0, nil); callError != nil {
		return nil, fmt.Errorf("schema violation: %w", callError)
	}
	return card, nil
}

// applyOverrides lays model_overrides over the cards.
func applyOverrides(cards []*Card, provider *ProviderDescriptor) ([]*Card, error) {
	if len(provider.ModelOverrides) == 0 {
		return cards, nil
	}
	result := make([]*Card, 0, len(cards))
	for _, card := range cards {
		raw, ok := provider.ModelOverrides[card.Name]
		if !ok {
			result = append(result, card)
			continue
		}
		var override Card
		if err := json.Unmarshal(raw, &override); err != nil {
			return nil, fmt.Errorf("decode override of %q: %w", card.Name, err)
		}
		result = append(result, mergeCard(card, &override))
	}
	return result, nil
}

func staticCards(provider *ProviderDescriptor) ([]*Card, error) {
	cards := make([]*Card, 0, len(provider.StaticModels))
	for _, raw := range provider.StaticModels {
		var card Card
		if err := json.Unmarshal(raw, &card); err != nil {
			return nil, fmt.Errorf("decode static card: %w", err)
		}
		cards = append(cards, &card)
	}
	return cards, nil
}

// GetModelInfos returns the catalog of a provider.
func (s *Service) GetModelInfos(ctx context.Context, providerID, typeKey string, providerConfig map[string]any) ([]models.ModelInfo, error) {
	pluginRecord, provider, err := s.ProviderDescriptor(typeKey)
	if err != nil {
		return nil, err
	}
	instance, err := s.instanceFor(ctx, providerID, typeKey, providerConfig)
	if err != nil {
		return nil, err
	}
	var cards []*Card
	catalog := providerCatalog{groups: map[string]string{}}
	if provider.ModelsPerCredential {
		catalog.credentials = map[string][]string{}
	}
	switch {
	case !provider.ModelsFunction:
		cards, err = staticCards(provider)
	case provider.Credentials != nil:
		_, store, _, _ := s.wiring()
		if store == nil {
			return nil, fmt.Errorf("credential storage is not available")
		}
		credentials, listError := store.List(ctx, providerID)
		if listError != nil {
			return nil, listError
		}
		usable := make([]*models.Credential, 0, len(credentials))
		for _, credential := range credentials {
			if !credential.Disabled {
				usable = append(usable, credential)
			}
		}
		if len(usable) == 0 {
			return []models.ModelInfo{}, nil
		}
		if !provider.ModelsPerCredential {
			cards, err = s.fetchCards(ctx, pluginRecord, instance, nil)
			break
		}
		known := s.catalogs.get(providerID).credentials
		merged := map[string]*Card{}
		order := []string{}
		var lastError error
		for _, credential := range usable {
			listed, fetchError := s.fetchCards(ctx, pluginRecord, instance, credential)
			if fetchError != nil {
				lastError = fetchError
				s.getLogger().Warn("Credential catalog fetch fails", "plugin", pluginRecord.ID, "provider_id", providerID, "credential_id", credential.ID, "error", fetchError.Error())
				// A failed fetch says nothing about the models of the
				// credential: it keeps the ones it listed before.
				for name, ids := range known {
					if slices.Contains(ids, credential.ID) {
						catalog.credentials[name] = append(catalog.credentials[name], credential.ID)
					}
				}
				continue
			}
			for _, card := range listed {
				if _, ok := merged[card.Name]; !ok {
					merged[card.Name] = card
					order = append(order, card.Name)
				}
				catalog.credentials[card.Name] = append(catalog.credentials[card.Name], credential.ID)
			}
		}
		if len(order) == 0 && lastError != nil {
			return nil, lastError
		}
		for _, name := range order {
			cards = append(cards, merged[name])
		}
	default:
		cards, err = s.fetchCards(ctx, pluginRecord, instance, nil)
	}
	if err != nil {
		return nil, err
	}
	if cards, err = applyOverrides(cards, provider); err != nil {
		return nil, err
	}
	infos := make([]models.ModelInfo, 0, len(cards))
	for _, card := range cards {
		if (len(card.InputModalities) > 0) != (len(card.OutputModalities) > 0) {
			reason := "missing_output_modalities"
			if len(card.InputModalities) == 0 {
				reason = "missing_input_modalities"
			}
			s.getLogger().Warn("Model card declares only one modality side", "plugin", pluginRecord.ID, "provider_id", providerID, "model", card.Name, "reason", reason)
		}
		info := card.ModelInfo()
		if provider.ModelsPerCredential {
			info.CredentialCount = len(catalog.credentials[card.Name])
		}
		if card.MeterGroup != "" {
			catalog.groups[card.Name] = card.MeterGroup
		}
		infos = append(infos, info)
	}
	if err := s.storeCatalog(ctx, providerID, catalog); err != nil {
		return nil, err
	}
	s.topics.publish(topicEvent{PluginID: pluginRecord.ID, ProviderID: providerID, Topic: TopicModels, Payload: []byte("{}")})
	return infos, nil
}

// fetchCards runs the models function, for one credential when credential
// is set.
func (s *Service) fetchCards(ctx context.Context, pluginRecord *PluginRecord, instance *models.ProviderInstance, credential *models.Credential) ([]*Card, error) {
	var cards []*Card
	err := s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindJob, timeout: catalogTimeout, event: map[string]any{"job": "models", "reason": "catalog"}}, func(inv *invocation) error {
		arguments := []lua.LValue{inv.ctxValue()}
		if credential != nil {
			arguments = append(arguments, inv.credentialValue(credential, ""))
		}
		results, err := inv.callFunction(inv.functions.models, 1, arguments...)
		if err != nil {
			return err
		}
		read, err := inv.readCards(results[0])
		if err != nil {
			return &crashError{cause: "models: " + err.Error()}
		}
		cards = read
		return nil
	})
	return cards, err
}
