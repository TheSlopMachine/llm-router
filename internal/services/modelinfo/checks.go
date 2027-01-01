package modelinfo

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
)

// ModelCheckRecord is the persisted latest health probe outcome for one model
// and credential. CredentialID is "" for provider-level checks.
type ModelCheckRecord struct {
	ProviderID   string
	ModelName    string
	CredentialID string
	OK           bool
	LatencyMs    int64
	Code         string
	Summary      string
	Error        string
	CheckedAt    time.Time
}

// SaveModelCheck upserts the latest health probe outcome for one
// (provider, model, credential) tuple.
func (s *GormService) SaveModelCheck(ctx context.Context, check ModelCheckRecord) error {
	if check.ProviderID == "" || check.ModelName == "" {
		return fmt.Errorf("save model check requires provider id and model name: %w", apierrors.ErrInvalidInput)
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	checkedAt := check.CheckedAt.UTC()
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	row := record.ModelCheckState{
		ProviderID:   check.ProviderID,
		ModelName:    check.ModelName,
		CredentialID: check.CredentialID,
		OK:           check.OK,
		LatencyMs:    check.LatencyMs,
		Code:         check.Code,
		Summary:      check.Summary,
		Error:        check.Error,
		CheckedAt:    checkedAt,
	}
	upsert := clause.OnConflict{
		Columns:   []clause.Column{{Name: "provider_id"}, {Name: "model_name"}, {Name: "credential_id"}},
		UpdateAll: true,
	}
	if err := query.Create(ctx, s.database.Cache, &row, upsert); err != nil {
		return db.Translate(err)
	}
	return nil
}

// ListModelChecks returns persisted probe outcomes for one provider, or for
// every provider when providerID is empty.
func (s *GormService) ListModelChecks(ctx context.Context, providerID string) ([]ModelCheckRecord, error) {
	if _, err := s.requireHandle(); err != nil {
		return nil, err
	}
	var clauses []clause.Expression
	if providerID != "" {
		clauses = append(clauses, clause.Eq{Column: "provider_id", Value: providerID})
	}
	rows, err := query.Find[record.ModelCheckState](ctx, s.database.Cache, clauses...)
	if err != nil {
		return nil, db.Translate(err)
	}
	checks := make([]ModelCheckRecord, 0, len(rows))
	for _, row := range rows {
		checks = append(checks, ModelCheckRecord{
			ProviderID:   row.ProviderID,
			ModelName:    row.ModelName,
			CredentialID: row.CredentialID,
			OK:           row.OK,
			LatencyMs:    row.LatencyMs,
			Code:         row.Code,
			Summary:      row.Summary,
			Error:        row.Error,
			CheckedAt:    row.CheckedAt,
		})
	}
	return checks, nil
}

// ForgetModelChecksForCredentials drops persisted probe outcomes owned by the
// given credentials.
func (s *GormService) ForgetModelChecksForCredentials(ctx context.Context, credentialIDs []string) error {
	if len(credentialIDs) == 0 {
		return nil
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	values := make([]any, len(credentialIDs))
	for index, id := range credentialIDs {
		values[index] = id
	}
	if _, err := query.Delete[record.ModelCheckState](ctx, s.database.Cache, clause.IN{Column: "credential_id", Values: values}); err != nil {
		return db.Translate(err)
	}
	return nil
}

// ForgetModelChecksForProvider drops persisted probe outcomes of a deleted
// provider.
func (s *GormService) ForgetModelChecksForProvider(ctx context.Context, providerID string) error {
	if providerID == "" {
		return nil
	}
	if _, err := s.requireHandle(); err != nil {
		return err
	}
	if _, err := query.Delete[record.ModelCheckState](ctx, s.database.Cache, clause.Eq{Column: "provider_id", Value: providerID}); err != nil {
		return db.Translate(err)
	}
	return nil
}
