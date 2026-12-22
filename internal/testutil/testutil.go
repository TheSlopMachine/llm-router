// Package testutil provides shared test utilities for llm-router tests.
package testutil

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/ranking"
)

// testCredentialKey is the fixed credential encryption key for tests.
var testCredentialKey = bytes.Repeat([]byte{0x5a}, credentialcipher.KeySize)

// InstallTestCredentialKey installs the fixed test key for credential data
// encryption. SetupTestSQLite calls it; tests opening databases another way
// call it directly.
func InstallTestCredentialKey(t testing.TB) {
	t.Helper()
	if err := credentialcipher.Install(testCredentialKey); err != nil {
		t.Fatalf("install test credential key: %v", err)
	}
}

// sqliteTemplateNames are the three database files of one fixture.
var sqliteTemplateNames = [3]string{
	"llm-router-test.sqlite3",
	"llm-router-test.cache.sqlite3",
	"llm-router-test.events.sqlite3",
}

var (
	sqliteTemplateOnce  sync.Once
	sqliteTemplateFiles [3][]byte
	sqliteTemplateError error
)

// loadSQLiteTemplate migrates one empty database set once per test binary
// and keeps the closed files in memory. Closing checkpoints each log, so
// every file is self-contained. Migrations are the slowest part of a
// fixture; copying bytes is cheap.
func loadSQLiteTemplate() ([3][]byte, error) {
	sqliteTemplateOnce.Do(func() {
		directory, err := os.MkdirTemp("", "llm-router-sqlite-template-*")
		if err != nil {
			sqliteTemplateError = fmt.Errorf("create template directory: %w", err)
			return
		}
		defer os.RemoveAll(directory)
		paths := [3]string{}
		for index, name := range sqliteTemplateNames {
			paths[index] = filepath.Join(directory, name)
		}
		database, err := db.OpenSQLite(context.Background(), paths[0], paths[1], paths[2])
		if err != nil {
			sqliteTemplateError = fmt.Errorf("open template sqlite: %w", err)
			return
		}
		if err := database.Close(); err != nil {
			sqliteTemplateError = fmt.Errorf("close template sqlite: %w", err)
			return
		}
		for index, path := range paths {
			contents, err := os.ReadFile(path)
			if err != nil {
				sqliteTemplateError = fmt.Errorf("read template file: %w", err)
				return
			}
			sqliteTemplateFiles[index] = contents
		}
	})
	return sqliteTemplateFiles, sqliteTemplateError
}

// SetupTestSQLite creates temporary SQLite database, cache and events
// files with the full migrated schema, copied from a per-binary template.
// Cleanup releases the pools without vacuum: the files go away with the
// test directory.
func SetupTestSQLite(t *testing.T) *db.Database {
	t.Helper()
	InstallTestCredentialKey(t)

	template, err := loadSQLiteTemplate()
	if err != nil {
		t.Fatalf("prepare sqlite template: %v", err)
	}
	directory := t.TempDir()
	paths := [3]string{}
	for index, name := range sqliteTemplateNames {
		paths[index] = filepath.Join(directory, name)
		if err := os.WriteFile(paths[index], template[index], 0o600); err != nil {
			t.Fatalf("write test sqlite file: %v", err)
		}
	}
	database, err := db.OpenSQLite(context.Background(), paths[0], paths[1], paths[2])
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}

	t.Cleanup(func() {
		if err := database.Release(); err != nil {
			t.Errorf("release test sqlite: %v", err)
		}
	})

	return database
}

// Eventually polls check every few milliseconds until it returns true.
// It fails the test with description when timeout passes first.
func Eventually(t testing.TB, timeout time.Duration, check func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %s: %s", timeout, description)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// LoadRanking stores body as the downloaded model ranking and returns a
// ranking service that loaded it.
func LoadRanking(t *testing.T, database *db.Database, body string) *ranking.Service {
	t.Helper()
	ctx := context.Background()
	row := record.Dataset{Name: ranking.DatasetName, Body: []byte(body), DownloadedAt: time.Now().UTC()}
	if err := query.Create(ctx, database.Cache, &row); err != nil {
		t.Fatalf("store model ranking: %v", err)
	}
	service := ranking.New(database)
	if err := service.Load(ctx); err != nil {
		t.Fatalf("load model ranking: %v", err)
	}
	return service
}

// MockAdapter is a simple, configurable test adapter using models types.
type MockAdapter struct {
	typeKey            string
	completeFunc       func(context.Context, []*models.Credential, *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error)
	completeStreamFunc func(context.Context, []*models.Credential, *models.ChatCompletionRequest, io.Writer) error
	validateFunc       func(map[string]any) error
	needsRefreshFunc   func(*models.Credential) bool
	refreshFunc        func(context.Context, *models.Credential) (map[string]any, error)
	modelInfosFunc     func(context.Context, *models.Credential, string) ([]models.ModelInfo, error)
	// Calls counts Complete invocations; SeenPools records each call's pool.
	Calls     int
	SeenPools [][]*models.Credential
}

// NewMockAdapter creates a mock adapter with sensible defaults.
func NewMockAdapter(typeKey string) *MockAdapter {
	return &MockAdapter{
		typeKey: typeKey,
		completeFunc: func(ctx context.Context, credentials []*models.Credential, request *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error) {
			return &models.ChatCompletionResponse{
				ID:      "mock-" + fmt.Sprintf("%d", time.Now().Unix()),
				Object:  "chat.completion",
				Created: time.Now().Unix(),
				Model:   string(request.Model),
				Choices: []models.ChatCompletionChoice{
					{
						Index: 0,
						Message: models.ChatMessage{
							Role:    "assistant",
							Content: "mock response",
						},
						FinishReason: "stop",
					},
				},
				Usage: models.ChatCompletionUsage{
					PromptTokens:     10,
					CompletionTokens: 5,
					TotalTokens:      15,
				},
			}, nil
		},
		completeStreamFunc: func(ctx context.Context, credentials []*models.Credential, request *models.ChatCompletionRequest, writer io.Writer) error {
			chunk := models.StreamChunk{
				ID:      "mock-stream",
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   string(request.Model),
				Choices: []models.StreamChunkChoice{
					{
						Index: 0,
						Delta: models.ChatMessage{
							Role:    "assistant",
							Content: "mock",
						},
					},
				},
			}
			data, _ := json.Marshal(chunk)
			fmt.Fprintf(writer, "data: %s\n\n", data)
			return nil
		},
		validateFunc: func(data map[string]any) error {
			if s, _ := data["api_key"].(string); s == "" {
				return fmt.Errorf("api_key required")
			}
			return nil
		},
		needsRefreshFunc: func(credential *models.Credential) bool {
			return false
		},
		refreshFunc: func(ctx context.Context, credential *models.Credential) (map[string]any, error) {
			return nil, fmt.Errorf("no refresh needed")
		},
		modelInfosFunc: func(ctx context.Context, credential *models.Credential, qualifier string) ([]models.ModelInfo, error) {
			return []models.ModelInfo{
				{
					Name:          "mock-model",
					DisplayName:   "Mock Model",
					ContextWindow: 4096,
					MaxTokens:     2048,
				},
			}, nil
		},
	}
}

func (m *MockAdapter) TypeKey() string { return m.typeKey }
func (m *MockAdapter) ValidateCredentials(data map[string]any) error {
	return m.validateFunc(data)
}
func (m *MockAdapter) Complete(ctx context.Context, credentials []*models.Credential, request *models.ChatCompletionRequest, _ map[string]any) (*models.ChatCompletionResponse, error) {
	m.Calls++
	m.SeenPools = append(m.SeenPools, credentials)
	return m.completeFunc(ctx, credentials, request)
}
func (m *MockAdapter) CompleteStream(ctx context.Context, credentials []*models.Credential, request *models.ChatCompletionRequest, writer io.Writer, _ map[string]any) error {
	m.Calls++
	m.SeenPools = append(m.SeenPools, credentials)
	return m.completeStreamFunc(ctx, credentials, request, writer)
}
func (m *MockAdapter) NeedsRefresh(credential *models.Credential) bool {
	return m.needsRefreshFunc(credential)
}
func (m *MockAdapter) RefreshCredential(ctx context.Context, credential *models.Credential) (map[string]any, error) {
	return m.refreshFunc(ctx, credential)
}
func (m *MockAdapter) GetModelInfos(ctx context.Context, credential *models.Credential, _ map[string]any) ([]models.ModelInfo, error) {
	return m.modelInfosFunc(ctx, credential, "")
}

// WithCompleteFunc configures the Complete behavior.
func (m *MockAdapter) WithCompleteFunc(f func(context.Context, []*models.Credential, *models.ChatCompletionRequest) (*models.ChatCompletionResponse, error)) *MockAdapter {
	m.completeFunc = f
	return m
}

// WithCompleteStreamFunc configures the CompleteStream behavior.
func (m *MockAdapter) WithCompleteStreamFunc(f func(context.Context, []*models.Credential, *models.ChatCompletionRequest, io.Writer) error) *MockAdapter {
	m.completeStreamFunc = f
	return m
}

// WithValidateFunc configures the ValidateCredentials behavior.
func (m *MockAdapter) WithValidateFunc(f func(map[string]any) error) *MockAdapter {
	m.validateFunc = f
	return m
}

// WithModelInfos configures the GetModelInfos behavior.
func (m *MockAdapter) WithModelInfos(modelInfos []models.ModelInfo) *MockAdapter {
	m.modelInfosFunc = func(ctx context.Context, credential *models.Credential, qualifier string) ([]models.ModelInfo, error) {
		return modelInfos, nil
	}
	return m
}

// WithNeedsRefreshFunc configures the NeedsRefresh behavior.
func (m *MockAdapter) WithNeedsRefreshFunc(f func(*models.Credential) bool) *MockAdapter {
	m.needsRefreshFunc = f
	return m
}

// WithRefreshFunc configures the RefreshCredential behavior.
func (m *MockAdapter) WithRefreshFunc(f func(context.Context, *models.Credential) (map[string]any, error)) *MockAdapter {
	m.refreshFunc = f
	return m
}

// BuildCredential creates a test credential with defaults.
func BuildCredential(providerID string, options ...func(*models.Credential)) *models.Credential {
	credential := &models.Credential{
		ID:         fmt.Sprintf("cred-%d", time.Now().UnixNano()),
		ProviderID: providerID,
		Data: map[string]any{
			"api_key": "test-key",
		},
		LastUsedAt: nil,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}
	for _, option := range options {
		option(credential)
	}
	return credential
}

// WithCredentialData sets credential data.
func WithCredentialData(data map[string]any) func(*models.Credential) {
	return func(credential *models.Credential) {
		credential.Data = data
	}
}

// WithCredentialExpiry sets credential expiry time.
func WithCredentialExpiry(t time.Time) func(*models.Credential) {
	return func(credential *models.Credential) {
		credential.ExpiresAt = &t
	}
}

// WithCredentialLastUsed sets last used time.
func WithCredentialLastUsed(t time.Time) func(*models.Credential) {
	return func(credential *models.Credential) {
		credential.LastUsedAt = &t
	}
}

// BuildToken creates a test token with defaults.
func BuildToken(options ...func(*models.RouterToken)) *models.RouterToken {
	token := &models.RouterToken{
		ID:        fmt.Sprintf("tok-%d", time.Now().UnixNano()),
		Name:      "test-token",
		TokenHash: "",
		Rules:     models.AccessRules{AllowedModels: []models.ModelId{}},
		CreatedAt: time.Now(),
	}
	for _, option := range options {
		option(token)
	}
	return token
}

// WithTokenRules sets token rules.
func WithTokenRules(rules models.AccessRules) func(*models.RouterToken) {
	return func(token *models.RouterToken) {
		token.Rules = rules
	}
}

// WithTokenName sets token name.
func WithTokenName(name string) func(*models.RouterToken) {
	return func(token *models.RouterToken) {
		token.Name = name
	}
}

// WithTokenHash sets token hash.
func WithTokenHash(hash string) func(*models.RouterToken) {
	return func(token *models.RouterToken) {
		token.TokenHash = hash
	}
}

// BuildRequest creates a test chat completion request.
func BuildRequest(model models.ModelId, options ...func(*models.ChatCompletionRequest)) *models.ChatCompletionRequest {
	request := &models.ChatCompletionRequest{
		Model: model,
		Messages: []models.ChatMessage{
			{Role: "user", Content: "test message"},
		},
	}
	for _, option := range options {
		option(request)
	}
	return request
}

// WithMessages sets request messages.
func WithMessages(messages []models.ChatMessage) func(*models.ChatCompletionRequest) {
	return func(request *models.ChatCompletionRequest) {
		request.Messages = messages
	}
}

// WithStreaming sets streaming flag.
func WithStreaming(stream bool) func(*models.ChatCompletionRequest) {
	return func(request *models.ChatCompletionRequest) {
		request.Stream = stream
	}
}

// BuildProvider creates a test provider instance.
func BuildProvider(typeKey string, options ...func(*models.ProviderInstance)) *models.ProviderInstance {
	providerInstance := &models.ProviderInstance{
		ID:      typeKey,
		Name:    typeKey,
		TypeKey: typeKey,
	}
	for _, option := range options {
		option(providerInstance)
	}
	return providerInstance
}

// WithProviderName sets provider name.
func WithProviderName(name string) func(*models.ProviderInstance) {
	return func(providerInstance *models.ProviderInstance) {
		providerInstance.Name = name
	}
}

// WithProviderQualifier sets provider qualifier.
func WithProviderQualifier(qualifier string) func(*models.ProviderInstance) {
	return func(providerInstance *models.ProviderInstance) {
		providerInstance.Qualifier = qualifier
		if qualifier != "" {
			providerInstance.ID = providerInstance.TypeKey + ":" + qualifier
		}
	}
}

// MakeAuthRequest creates an HTTP request with bearer token.
func MakeAuthRequest(method, url, token string, body io.Reader) *http.Request {
	request := httptest.NewRequest(method, url, body)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}

// SSEEvent is one Server-Sent Events frame. Name is empty for frames
// without an event line (OpenAI chat streams).
type SSEEvent struct {
	Name string
	Data string
}

// ParseSSE reads frames separated by blank lines. It fails on a line that
// is neither a field nor a comment, so a body that is not SSE is an error.
func ParseSSE(reader io.Reader) ([]SSEEvent, error) {
	var events []SSEEvent
	var current SSEEvent
	var dataLines []string
	flush := func() {
		if current.Name == "" && len(dataLines) == 0 {
			return
		}
		current.Data = strings.Join(dataLines, "\n")
		events = append(events, current)
		current = SSEEvent{}
		dataLines = nil
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			current.Name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		default:
			return nil, fmt.Errorf("line %q is not an SSE field", line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	flush()
	return events, nil
}

// ParseChatStream parses an OpenAI chat stream into chunks. The stream
// must end with the data: [DONE] terminator.
func ParseChatStream(reader io.Reader) ([]models.StreamChunk, error) {
	events, err := ParseSSE(reader)
	if err != nil {
		return nil, err
	}
	var chunks []models.StreamChunk
	terminated := false
	for _, event := range events {
		if terminated {
			return nil, fmt.Errorf("frame %q after [DONE]", event.Data)
		}
		if event.Data == "[DONE]" {
			terminated = true
			continue
		}
		var chunk models.StreamChunk
		if err := json.Unmarshal([]byte(event.Data), &chunk); err != nil {
			return nil, fmt.Errorf("decode chunk %q: %w", event.Data, err)
		}
		chunks = append(chunks, chunk)
	}
	if !terminated {
		return nil, fmt.Errorf("stream ended without [DONE]")
	}
	return chunks, nil
}
