// Package healthcheck owns failure-triggered credential tests.
//
// A failed request marks its credentials suspect through SuspectFailed.
// The service runs the provider's test_credential at most once per
// test_cooldown in a detached goroutine with a bounded timeout, coalescing
// concurrent suspects into one test. The plugin runtime applies the test's
// effect (block or reject); this service stamps the last test time.
package healthcheck

import (
	"context"
	"log/slog"
	"sync"
	"time"

	stdErrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/repository"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// CheckTimeout bounds one detached credential test.
const CheckTimeout = 2 * time.Minute

// Record is one credential's test state, keyed by credential ID.
type Record struct {
	CredentialID string    `json:"credential_id"`
	LastCheckAt  time.Time `json:"last_check_at"`
	LastStatus   string    `json:"last_status,omitempty"`
}

// PluginTests is the luaplugin surface this service needs.
type PluginTests interface {
	HasHandler(typeKey, handler string) bool
	HealthCooldown(typeKey string) time.Duration
	TestCredential(ctx context.Context, providerID, typeKey string, credential *models.Credential) (luaplugin.TestResult, error)
}

// CredentialStore fetches credentials.
type CredentialStore interface {
	Get(ctx context.Context, id string) (*models.Credential, error)
}

// GormService dispatches failure-triggered credential tests with a cooldown
// per credential and one test in flight per credential.
type GormService struct {
	database        *db.Database
	lua             PluginTests
	credentialStore CredentialStore
	logger          *slog.Logger

	mu       sync.Mutex
	inflight map[string]bool
}

// NewGormService builds the service. lua and credentialStore may be nil:
// tests are off then. Construction performs no I/O.
func NewGormService(database *db.Database, lua PluginTests, credentialStore CredentialStore) *GormService {
	return &GormService{database: database, lua: lua, credentialStore: credentialStore, inflight: map[string]bool{}}
}

// SetLogger wires structured logging.
func (s *GormService) SetLogger(l *slog.Logger) { s.logger = l }

// Get returns one credential's test state. A miss returns the not-found
// sentinel.
func (s *GormService) Get(ctx context.Context, credentialID string) (*Record, error) {
	store := repository.NewGormRepository[record.CredentialHealth](s.database.Cache, "credential_id")
	row, err := store.Get(ctx, clause.Eq{Column: clause.Column{Name: "credential_id"}, Value: credentialID})
	if err != nil {
		if stdErrors.Is(err, apierrors.ErrNotFound) {
			return nil, apierrors.NewNotFoundError("credential health", credentialID)
		}
		return nil, err
	}
	return fromHealthRow(row), nil
}

// Stamp records a test status for one credential with the current UTC
// time. Rows reference credentials softly: readers skip rows without a
// credential.
func (s *GormService) Stamp(ctx context.Context, credentialID, status string) error {
	if credentialID == "" {
		return stdErrors.New("credential health id is required")
	}
	row := toHealthRow(&Record{CredentialID: credentialID, LastCheckAt: time.Now().UTC(), LastStatus: status})
	return s.database.Cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		store := repository.NewGormRepository[record.CredentialHealth](transaction, "credential_id")
		return store.Upsert(ctx, row)
	})
}

func (s *GormService) debug(message string, arguments ...any) {
	if s.logger != nil {
		s.logger.Debug(message, arguments...)
	}
}

// SuspectFailed starts a detached test unless the provider has no
// test_credential, a test ran within the cooldown, or one is in flight.
// It never blocks and never fails the caller.
func (s *GormService) SuspectFailed(pluginID, typeKey, credentialID string) {
	if s.lua == nil || s.credentialStore == nil || credentialID == "" {
		s.debug("Credential test dependencies missing, skipping test", "credential_id", credentialID, "type", typeKey)
		return
	}
	if !s.lua.HasHandler(typeKey, "test_credential") {
		s.debug("Credential test missing, skipping test", "credential_id", credentialID, "type", typeKey)
		return
	}
	s.mu.Lock()
	if s.inflight[credentialID] {
		s.mu.Unlock()
		s.debug("Credential test already in flight", "credential_id", credentialID, "type", typeKey)
		return
	}
	s.inflight[credentialID] = true
	s.mu.Unlock()
	if entry, err := s.Get(context.Background(), credentialID); err == nil && entry != nil {
		if time.Now().Before(entry.LastCheckAt.Add(s.lua.HealthCooldown(typeKey))) {
			s.done(credentialID)
			s.debug("Credential test cooldown active, skipping test", "credential_id", credentialID, "type", typeKey)
			return
		}
	}
	go s.run(typeKey, credentialID)
}

func (s *GormService) done(credentialID string) {
	s.mu.Lock()
	delete(s.inflight, credentialID)
	s.mu.Unlock()
}

// run executes one detached test and stamps its status.
func (s *GormService) run(typeKey, credentialID string) {
	defer s.done(credentialID)
	ctx, cancel := context.WithTimeout(context.Background(), CheckTimeout)
	defer cancel()
	credential, err := s.credentialStore.Get(ctx, credentialID)
	if err != nil || credential == nil {
		s.debug("Credential test lookup fails, skipping test", "credential_id", credentialID, "type", typeKey)
		return
	}
	result, err := s.lua.TestCredential(ctx, credential.ProviderID, typeKey, credential)
	if err != nil {
		s.stamp(credentialID, luaplugin.TestUnknown)
		if s.logger != nil {
			s.logger.Warn("Credential test fails", "credential_id", credentialID, "type", typeKey, "error", err)
		}
		return
	}
	s.stamp(credentialID, result.Status)
	s.debug("Credential test status recorded", "credential_id", credentialID, "type", typeKey, "status", result.Status)
}

func (s *GormService) stamp(credentialID, status string) {
	if err := s.Stamp(context.Background(), credentialID, status); err != nil && s.logger != nil {
		s.logger.Warn("Credential test stamp fails", "credential_id", credentialID, "status", status, "error", err)
	}
}

func toHealthRow(entry *Record) record.CredentialHealth {
	return record.CredentialHealth{CredentialID: entry.CredentialID, LastCheckAt: entry.LastCheckAt, LastStatus: entry.LastStatus}
}

func fromHealthRow(row record.CredentialHealth) *Record {
	return &Record{CredentialID: row.CredentialID, LastCheckAt: row.LastCheckAt, LastStatus: row.LastStatus}
}
