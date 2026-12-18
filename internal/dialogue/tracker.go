package dialogue

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

const (
	// SessionTTL bounds how long dialogue fingerprints stay live in cache.
	SessionTTL = 15 * time.Minute

	// StoragePluginID isolates router-owned dialogue session rows from plugin
	// scopes inside the shared plugin_storage cache table.
	StoragePluginID = "_router"

	// StorageScope identifies dialogue session rows inside plugin_storage.
	StorageScope = "_dialogue_session"

	explicitKeyPrefix = "explicit:"
)

// Store is the cache storage surface required by Tracker. luaplugin.Service
// implements this interface directly without a cycle.
type Store interface {
	SetStorageSQLite(ctx context.Context, pluginID, scope, key string, value any, timeToLive time.Duration) error
	GetStorageSQLite(ctx context.Context, pluginID, scope, key string) (any, error)
	TakeStorageSQLite(ctx context.Context, pluginID, scope, key string) (any, time.Duration, bool, error)
}

// SessionState is the JSON payload persisted per dialogue prefix hash or
// explicit session identifier.
type SessionState struct {
	SessionID   string            `json:"session_id"`
	Credentials map[string]string `json:"credentials,omitempty"`
	PeerNodeID  string            `json:"peer_node_id,omitempty"`
	PeerShareID string            `json:"peer_share_id,omitempty"`
}

func (s SessionState) clone() SessionState {
	copyState := SessionState{
		SessionID:   s.SessionID,
		PeerNodeID:  s.PeerNodeID,
		PeerShareID: s.PeerShareID,
	}
	if len(s.Credentials) > 0 {
		copyState.Credentials = maps.Clone(s.Credentials)
	}
	return copyState
}

// Tracker resolves and advances dialogue sessions across stateless requests.
type Tracker struct {
	store  Store
	logger *slog.Logger
}

// NewTracker constructs a dialogue Tracker backed by store.
func NewTracker(store Store, logger *slog.Logger) *Tracker {
	return &Tracker{store: store, logger: logger}
}

type sessionContextKey struct{}

type clientSessionIDContextKey struct{}

// WithClientSessionID stores an explicit X-Session-ID header value on ctx so
// router entry points can read it uniformly across OpenAI, Anthropic,
// Responses, Google, and peer routes.
func WithClientSessionID(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, clientSessionIDContextKey{}, sessionID)
}

// ClientSessionIDFromContext returns the explicit X-Session-ID header value
// attached to ctx, or empty when absent.
func ClientSessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sessionID, _ := ctx.Value(clientSessionIDContextKey{}).(string)
	return sessionID
}

// WithSession attaches session to ctx so inner virtual-member, plugin, generic,
// and network layers reuse the outer conversation identity.
func WithSession(ctx context.Context, session *Session) context.Context {
	if session == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionContextKey{}, session)
}

// SessionFromContext returns the active dialogue session on ctx, or nil.
func SessionFromContext(ctx context.Context) *Session {
	if ctx == nil {
		return nil
	}
	session, _ := ctx.Value(sessionContextKey{}).(*Session)
	return session
}

// Session holds the resolved session identity and mutable affinity hints for
// one routed request.
type Session struct {
	tracker     *Tracker
	explicitKey string
	trimmedHash string
	requestHash Hash

	mutex       sync.RWMutex
	state       SessionState
	poppedState *SessionState
	poppedTTL   time.Duration
	committed   bool
	rolledBack  bool
}

// Acquire resolves the session for an incoming request. Explicit client
// session identifiers reuse state non-destructively; implicit conversations
// atomically pop the trimmed prefix hash so concurrent branches diverge.
func (t *Tracker) Acquire(ctx context.Context, clientSessionID string, messages []models.ChatMessage) *Session {
	trimmedHash, requestHash, hasAssistant := Fingerprint(messages)
	session := &Session{
		tracker:     t,
		trimmedHash: trimmedHash,
		requestHash: requestHash,
	}
	if normalized := NormalizeSessionID(clientSessionID); normalized != "" {
		session.explicitKey = explicitKeyPrefix + normalized
		session.state = SessionState{SessionID: normalized}
		if t != nil && t.store != nil {
			raw, err := t.store.GetStorageSQLite(ctx, StoragePluginID, StorageScope, session.explicitKey)
			if err != nil {
				t.warn("Loading explicit dialogue session fails", "error", err)
			} else if loaded, ok := decodeSessionState(raw); ok {
				loaded.SessionID = normalized
				session.state = loaded
			}
		}
		return session
	}
	if hasAssistant && t != nil && t.store != nil {
		raw, remainingTTL, found, err := t.store.TakeStorageSQLite(ctx, StoragePluginID, StorageScope, trimmedHash)
		if err != nil {
			t.warn("Taking dialogue session fails", "error", err)
		} else if found {
			if loaded, ok := decodeSessionState(raw); ok && loaded.SessionID != "" {
				session.state = loaded
				popped := loaded.clone()
				session.poppedState = &popped
				session.poppedTTL = remainingTTL
				return session
			}
		}
	}
	session.state = SessionState{SessionID: NewSessionID()}
	return session
}

// ID returns the canonical session UUID string.
func (s *Session) ID() string {
	if s == nil {
		return ""
	}
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.state.SessionID
}

// Credential returns the last winning credential ID for providerID in this
// session, or empty when none is recorded.
func (s *Session) Credential(providerID string) string {
	if s == nil || providerID == "" {
		return ""
	}
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.state.Credentials[providerID]
}

// SetCredential records the winning credential ID for providerID on this
// session.
func (s *Session) SetCredential(providerID, credentialID string) {
	if s == nil || providerID == "" || credentialID == "" {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.state.Credentials == nil {
		s.state.Credentials = map[string]string{}
	}
	s.state.Credentials[providerID] = credentialID
}

// Peer returns the last winning node and share identifiers for this session.
func (s *Session) Peer() (nodeID string, shareID string) {
	if s == nil {
		return "", ""
	}
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.state.PeerNodeID, s.state.PeerShareID
}

// SetPeer records the winning node and share identifiers on this session.
func (s *Session) SetPeer(nodeID, shareID string) {
	if s == nil || nodeID == "" {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.state.PeerNodeID = nodeID
	s.state.PeerShareID = shareID
}

// Commit stores the session state under the extended dialogue hash (and under
// the explicit key when present) with a 15-minute TTL.
func (s *Session) Commit(ctx context.Context, assistantMessage models.ChatMessage) {
	if s == nil || s.tracker == nil || s.tracker.store == nil {
		return
	}
	s.mutex.Lock()
	if s.committed {
		s.mutex.Unlock()
		return
	}
	s.committed = true
	snapshot := s.state.clone()
	explicitKey := s.explicitKey
	requestHash := s.requestHash
	s.mutex.Unlock()

	if snapshot.SessionID == "" {
		return
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		s.tracker.warn("Encoding dialogue session fails", "error", err)
		return
	}
	value := string(encoded)
	newHash := Extend(requestHash, assistantMessage).String()
	if err := s.tracker.store.SetStorageSQLite(ctx, StoragePluginID, StorageScope, newHash, value, SessionTTL); err != nil {
		s.tracker.warn("Storing dialogue session fails", "error", err)
	}
	if explicitKey != "" {
		if err := s.tracker.store.SetStorageSQLite(ctx, StoragePluginID, StorageScope, explicitKey, value, SessionTTL); err != nil {
			s.tracker.warn("Storing explicit dialogue session fails", "error", err)
		}
	}
}

// Rollback restores a popped prefix entry when a request fails before
// delivering output so client retries keep their warm session.
func (s *Session) Rollback(ctx context.Context) {
	if s == nil || s.tracker == nil || s.tracker.store == nil {
		return
	}
	s.mutex.Lock()
	if s.committed || s.rolledBack || s.poppedState == nil || s.trimmedHash == "" {
		s.mutex.Unlock()
		return
	}
	s.rolledBack = true
	snapshot := s.poppedState.clone()
	trimmedHash := s.trimmedHash
	timeToLive := s.poppedTTL
	s.mutex.Unlock()

	if timeToLive <= 0 {
		return
	}
	if timeToLive < time.Second {
		timeToLive = time.Second
	}
	if timeToLive > SessionTTL {
		timeToLive = SessionTTL
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		s.tracker.warn("Encoding rolled-back dialogue session fails", "error", err)
		return
	}
	if err := s.tracker.store.SetStorageSQLite(ctx, StoragePluginID, StorageScope, trimmedHash, string(encoded), timeToLive); err != nil {
		s.tracker.warn("Restoring dialogue session fails", "error", err)
	}
}

func decodeSessionState(raw any) (SessionState, bool) {
	text, ok := raw.(string)
	if !ok || text == "" {
		return SessionState{}, false
	}
	var state SessionState
	if err := json.Unmarshal([]byte(text), &state); err != nil {
		return SessionState{}, false
	}
	return state, true
}

func (t *Tracker) warn(message string, arguments ...any) {
	if t == nil || t.logger == nil {
		return
	}
	t.logger.Warn(message, arguments...)
}
