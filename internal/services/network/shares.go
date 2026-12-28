package network

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// share is one stored share with its picked models and credentials.
type share struct {
	record.NetworkShare
	models      []string
	credentials []string
}

// unshareable reports provider types that can never be offered: a
// network-backed row has no keys of its own, so offering it would resell a
// peer's capacity, and a virtual model routes to members that may pool
// peers.
func unshareable(typeKey string) bool {
	return typeKey == provider.TypeNetwork || typeKey == provider.TypeVirtual
}

func (s store) shares(ctx context.Context, networkID string) ([]share, error) {
	rows, err := query.Find[record.NetworkShare](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID})
	if err != nil {
		return nil, db.Translate(err)
	}
	output := make([]share, 0, len(rows))
	for _, row := range rows {
		loaded, err := s.loadShareChildren(ctx, row)
		if err != nil {
			return nil, err
		}
		output = append(output, loaded)
	}
	sort.Slice(output, func(i, j int) bool { return output[i].ProviderID < output[j].ProviderID })
	return output, nil
}

func (s store) share(ctx context.Context, networkID, shareID string) (share, error) {
	row, err := query.First[record.NetworkShare](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID}, clause.Eq{Column: "id", Value: shareID})
	if err != nil {
		translated := db.Translate(err)
		if errors.Is(translated, apierrors.ErrNotFound) {
			return share{}, apierrors.NewNotFoundError("share", shareID)
		}
		return share{}, translated
	}
	return s.loadShareChildren(ctx, row)
}

func (s store) loadShareChildren(ctx context.Context, row record.NetworkShare) (share, error) {
	modelRows, err := query.Find[record.NetworkShareModel](ctx, s.database.Handle, clause.Eq{Column: "share_id", Value: row.ID})
	if err != nil {
		return share{}, db.Translate(err)
	}
	credentialRows, err := query.Find[record.NetworkShareCredential](ctx, s.database.Handle, clause.Eq{Column: "share_id", Value: row.ID})
	if err != nil {
		return share{}, db.Translate(err)
	}
	loaded := share{NetworkShare: row, models: []string{}, credentials: []string{}}
	for _, modelRow := range modelRows {
		loaded.models = append(loaded.models, modelRow.Model)
	}
	for _, credentialRow := range credentialRows {
		loaded.credentials = append(loaded.credentials, credentialRow.CredentialID)
	}
	sort.Strings(loaded.models)
	sort.Strings(loaded.credentials)
	return loaded, nil
}

// putShare creates a share or replaces one with its children in one
// transaction.
func (s store) putShare(ctx context.Context, row record.NetworkShare, modelNames, credentialIDs []string, replace bool) error {
	return s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if replace {
			if _, err := query.Delete[record.NetworkShareModel](ctx, transaction, clause.Eq{Column: "share_id", Value: row.ID}); err != nil {
				return db.Translate(err)
			}
			if _, err := query.Delete[record.NetworkShareCredential](ctx, transaction, clause.Eq{Column: "share_id", Value: row.ID}); err != nil {
				return db.Translate(err)
			}
			conflict := clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}
			if err := query.Create(ctx, transaction, &row, conflict); err != nil {
				return db.Translate(err)
			}
		} else if err := query.Create(ctx, transaction, &row); err != nil {
			return db.Translate(err)
		}
		for _, name := range modelNames {
			child := record.NetworkShareModel{ShareID: row.ID, Model: name}
			if err := query.Create(ctx, transaction, &child); err != nil {
				return db.Translate(err)
			}
		}
		for _, credentialID := range credentialIDs {
			child := record.NetworkShareCredential{ShareID: row.ID, CredentialID: credentialID}
			if err := query.Create(ctx, transaction, &child); err != nil {
				return db.Translate(err)
			}
		}
		return nil
	})
}

func (s store) deleteShare(ctx context.Context, networkID, shareID string) error {
	affected, err := query.Delete[record.NetworkShare](ctx, s.database.Handle, clause.Eq{Column: "network_id", Value: networkID}, clause.Eq{Column: "id", Value: shareID})
	if err != nil {
		return db.Translate(err)
	}
	if affected == 0 {
		return apierrors.NewNotFoundError("share", shareID)
	}
	return nil
}

// validateShare checks a share input against the provider it names and
// returns the normalized model names and credential ids.
func (s *Service) validateShare(ctx context.Context, input models.NetworkShareInput) (*models.ProviderInstance, []string, []string, error) {
	providerID := strings.TrimSpace(input.ProviderID)
	if providerID == "" {
		return nil, nil, nil, apierrors.NewValidationError("provider_id", "is required")
	}
	instance, err := s.providers.Get(ctx, providerID)
	if err != nil {
		return nil, nil, nil, err
	}
	if unshareable(instance.TypeKey) {
		return nil, nil, nil, apierrors.ErrProviderUnshareable
	}
	if input.MaxConcurrent < 0 {
		return nil, nil, nil, apierrors.NewValidationError("max_concurrent", "must be 0 or more")
	}
	modelNames := []string{}
	if !input.AllModels {
		seen := map[string]bool{}
		for _, name := range input.Models {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			modelNames = append(modelNames, name)
		}
		if len(modelNames) == 0 {
			return nil, nil, nil, apierrors.NewValidationError("models", "pick at least one model or share all models")
		}
	}
	credentialIDs := []string{}
	if !input.AllCredentials && s.providers.CredentialsEnabled(instance.TypeKey) {
		owned, err := s.credentials.ListByProvider(ctx, providerID)
		if err != nil {
			return nil, nil, nil, err
		}
		belongs := map[string]bool{}
		for _, credential := range owned {
			belongs[credential.ID] = true
		}
		seen := map[string]bool{}
		for _, credentialID := range input.CredentialIDs {
			if seen[credentialID] {
				continue
			}
			if !belongs[credentialID] {
				return nil, nil, nil, apierrors.NewValidationError("credential_ids", fmt.Sprintf("credential %q does not belong to the provider", credentialID))
			}
			seen[credentialID] = true
			credentialIDs = append(credentialIDs, credentialID)
		}
		if len(credentialIDs) == 0 {
			return nil, nil, nil, apierrors.NewValidationError("credential_ids", "pick at least one key or share all keys")
		}
	}
	return instance, modelNames, credentialIDs, nil
}

// CreateShare offers a local provider to a network.
func (s *Service) CreateShare(ctx context.Context, networkID string, input models.NetworkShareInput) (*models.NetworkShare, error) {
	if _, err := s.requireMember(networkID); err != nil {
		return nil, err
	}
	instance, modelNames, credentialIDs, err := s.validateShare(ctx, input)
	if err != nil {
		return nil, err
	}
	row := record.NetworkShare{
		ID:             uuid.NewString(),
		NetworkID:      networkID,
		ProviderID:     instance.ID,
		AllModels:      input.AllModels,
		AllCredentials: input.AllCredentials,
		MaxConcurrent:  input.MaxConcurrent,
		CreatedAt:      util.Now(),
	}
	if err := s.store.putShare(ctx, row, modelNames, credentialIDs, false); err != nil {
		if errors.Is(err, apierrors.ErrAlreadyExists) {
			return nil, fmt.Errorf("provider %q is already shared with this network: %w", instance.ID, apierrors.ErrAlreadyExists)
		}
		return nil, err
	}
	s.logger.Info("Network share created", "network_id", networkID, "provider_id", instance.ID)
	s.offersChanged(networkID)
	return s.shareView(ctx, networkID, row.ID)
}

// UpdateShare replaces a share. The provider of a share never changes.
func (s *Service) UpdateShare(ctx context.Context, networkID, shareID string, input models.NetworkShareInput) (*models.NetworkShare, error) {
	if _, err := s.requireMember(networkID); err != nil {
		return nil, err
	}
	stored, err := s.store.share(ctx, networkID, shareID)
	if err != nil {
		return nil, err
	}
	input.ProviderID = stored.ProviderID
	_, modelNames, credentialIDs, err := s.validateShare(ctx, input)
	if err != nil {
		return nil, err
	}
	row := stored.NetworkShare
	row.AllModels = input.AllModels
	row.AllCredentials = input.AllCredentials
	row.MaxConcurrent = input.MaxConcurrent
	if err := s.store.putShare(ctx, row, modelNames, credentialIDs, true); err != nil {
		return nil, err
	}
	s.logger.Info("Network share updated", "network_id", networkID, "provider_id", row.ProviderID)
	s.offersChanged(networkID)
	return s.shareView(ctx, networkID, shareID)
}

// DeleteShare stops offering a provider.
func (s *Service) DeleteShare(ctx context.Context, networkID, shareID string) error {
	if err := s.store.deleteShare(ctx, networkID, shareID); err != nil {
		return err
	}
	s.logger.Info("Network share deleted", "network_id", networkID, "share_id", shareID)
	if runtime := s.runtime(networkID); runtime != nil {
		runtime.mutex.Lock()
		delete(runtime.shareServed, shareID)
		runtime.mutex.Unlock()
	}
	s.offersChanged(networkID)
	return nil
}

func (s *Service) shareView(ctx context.Context, networkID, shareID string) (*models.NetworkShare, error) {
	views, err := s.shareViews(ctx, networkID)
	if err != nil {
		return nil, err
	}
	for i := range views {
		if views[i].ID == shareID {
			return &views[i], nil
		}
	}
	return nil, apierrors.NewNotFoundError("share", shareID)
}

// shareViews renders the shares of a network with the key count of each
// provider and the requests each share served since the runtime started.
func (s *Service) shareViews(ctx context.Context, networkID string) ([]models.NetworkShare, error) {
	shares, err := s.store.shares(ctx, networkID)
	if err != nil {
		return nil, err
	}
	served := map[string]int64{}
	if runtime := s.runtime(networkID); runtime != nil {
		served = runtime.servedByShare()
	}
	output := make([]models.NetworkShare, 0, len(shares))
	for _, stored := range shares {
		view := models.NetworkShare{
			ID:             stored.ID,
			ProviderID:     stored.ProviderID,
			ProviderName:   stored.ProviderID,
			AllModels:      stored.AllModels,
			Models:         stored.models,
			AllCredentials: stored.AllCredentials,
			CredentialIDs:  stored.credentials,
			MaxConcurrent:  stored.MaxConcurrent,
			Served:         served[stored.ID],
			CreatedAt:      stored.CreatedAt,
		}
		if instance, err := s.providers.Get(ctx, stored.ProviderID); err == nil {
			view.ProviderName = instance.Name
			total, err := s.providerKeyCount(ctx, instance.ID)
			if err != nil {
				return nil, err
			}
			view.TotalKeys = total
		}
		output = append(output, view)
	}
	return output, nil
}

// providerKeyCount counts the keys of a provider: the total a share with
// picked keys is shown against.
func (s *Service) providerKeyCount(ctx context.Context, providerID string) (int, error) {
	all, err := s.credentials.ListByProvider(ctx, providerID)
	if err != nil {
		return 0, err
	}
	return len(all), nil
}

// usableKeys lists the usable keys a share covers. Their count weighs the
// offer.
func (s *Service) usableKeys(ctx context.Context, instance *models.ProviderInstance, stored share) ([]string, error) {
	all, err := s.credentials.ListByProvider(ctx, instance.ID)
	if err != nil {
		return nil, err
	}
	picked := map[string]bool{}
	for _, credentialID := range stored.credentials {
		picked[credentialID] = true
	}
	covered := make([]*models.Credential, 0, len(all))
	for _, credential := range all {
		if stored.AllCredentials || picked[credential.ID] {
			covered = append(covered, credential)
		}
	}
	return s.UsableKeys(ctx, covered)
}

// UsableKeys lists the ids of the keys that can take a request now: enabled, not
// expired, not closed as a whole and not reported unhealthy. It weighs offers and
// the local leg of a pool alike. When exhausted limits are all that is left, it
// returns those keys: the capacity of the offer then tells peers when it serves
// again.
func (s *Service) UsableKeys(ctx context.Context, credentials []*models.Credential) ([]string, error) {
	usable, exhausted := []string{}, []string{}
	for _, credential := range credentials {
		if credential.Disabled || credential.IsExpired() {
			continue
		}
		if s.meters != nil {
			if closure := s.meters.Closed(credential.ProviderID, credential.ID, "", ""); closure != nil {
				if closure.Meter != "" {
					exhausted = append(exhausted, credential.ID)
				}
				continue
			}
		}
		if s.health != nil {
			verdict, err := s.health.Get(ctx, credential.ID)
			if err != nil && !errors.Is(err, apierrors.ErrNotFound) {
				return nil, err
			}
			if verdict != nil && verdict.LastStatus == healthUnhealthy {
				continue
			}
		}
		usable = append(usable, credential.ID)
	}
	if len(usable) == 0 {
		return exhausted, nil
	}
	return usable, nil
}

// shareGrant is the access a peer request for one share runs under: the
// shared provider, its shared models and its shared keys.
func shareGrant(networkID string, stored share) *models.Grant {
	rules := models.AccessRules{
		AllowedProviders: []string{stored.ProviderID},
		AllowedModels:    []models.ModelId{},
		AllowAllModels:   stored.AllModels,
		CredentialScopes: []models.CredentialScope{{ProviderID: stored.ProviderID, All: stored.AllCredentials, CredentialIDs: stored.credentials}},
	}
	for _, name := range stored.models {
		rules.AllowedModels = append(rules.AllowedModels, models.ModelId(stored.ProviderID+"/"+name))
	}
	return &models.Grant{Subject: models.GrantSubjectNetwork, SubjectID: networkID, Rules: rules}
}
