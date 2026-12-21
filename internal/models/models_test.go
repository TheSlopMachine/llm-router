package models

import (
	"testing"
	"time"
)

// ─────────────────────────────────────────────
// ModelId Tests
// ─────────────────────────────────────────────

func TestModelId_Parse_Valid(t *testing.T) {
	tests := []struct {
		input     ModelId
		wantProv  string
		wantModel string
	}{
		{"openai/gpt-4", "openai", "gpt-4"},
		{"anthropic/claude-3", "anthropic", "claude-3"},
		{"openai:azure/gpt-4", "openai:azure", "gpt-4"},
		{"demo/test-model", "demo", "test-model"},
	}

	for _, tt := range tests {
		t.Run(string(tt.input), func(t *testing.T) {
			prov, model, err := tt.input.Parse()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if prov != tt.wantProv {
				t.Errorf("provider: got %q, want %q", prov, tt.wantProv)
			}
			if model != tt.wantModel {
				t.Errorf("model: got %q, want %q", model, tt.wantModel)
			}
		})
	}
}

func TestModelId_Parse_Invalid(t *testing.T) {
	tests := []struct {
		input ModelId
	}{
		{"invalid"},
		{"no-slash-here"},
		{""},
	}

	for _, tt := range tests {
		t.Run(string(tt.input), func(t *testing.T) {
			_, _, err := tt.input.Parse()
			if err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

func TestModelId_ParseFull_WithoutQualifier(t *testing.T) {
	input := ModelId("openai/gpt-4")
	adapterType, qualifier, model, err := input.ParseFull()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if adapterType != "openai" {
		t.Errorf("adapterType: got %q, want %q", adapterType, "openai")
	}
	if qualifier != "" {
		t.Errorf("qualifier: got %q, want empty", qualifier)
	}
	if model != "gpt-4" {
		t.Errorf("model: got %q, want %q", model, "gpt-4")
	}
}

func TestModelId_ParseFull_WithQualifier(t *testing.T) {
	input := ModelId("openai:azure/gpt-4")
	adapterType, qualifier, model, err := input.ParseFull()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if adapterType != "openai" {
		t.Errorf("adapterType: got %q, want %q", adapterType, "openai")
	}
	if qualifier != "azure" {
		t.Errorf("qualifier: got %q, want %q", qualifier, "azure")
	}
	if model != "gpt-4" {
		t.Errorf("model: got %q, want %q", model, "gpt-4")
	}
}

func TestModelId_Name(t *testing.T) {
	tests := []struct {
		input ModelId
		want  string
	}{
		{"groq/openai/gpt-oss-20b", "openai/gpt-oss-20b"},
		{"google/gemini-2.5-pro", "gemini-2.5-pro"},
		{"invalid", "invalid"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := tt.input.Name(); got != tt.want {
			t.Errorf("Name(%q): got %q, want %q", tt.input, got, tt.want)
		}
	}
}

// ─────────────────────────────────────────────
// AccessRules Tests
// ─────────────────────────────────────────────

func TestTokenRules_Allows_DenyAll_Empty(t *testing.T) {
	rules := AccessRules{}
	if rules.Allows("openai/gpt-4") {
		t.Error("empty rules without AllowAll should deny all")
	}
	if rules.AllowsProvider("openai") {
		t.Error("empty providers without AllowAll should deny")
	}
	if rules.AllowsCredential("openai", "cred-1") {
		t.Error("empty credentials without AllowAll should deny")
	}
}

func TestTokenRules_Allows_AllowAll(t *testing.T) {
	rules := AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true}
	if !rules.Allows("openai/gpt-4") {
		t.Error("AllowAll should allow any model")
	}
	if !rules.AllowsProvider("openai") {
		t.Error("AllowAllProviders should allow any provider")
	}
	if !rules.AllowsCredential("openai", "cred-1") {
		t.Error("AllowAllCredentials should allow any credential")
	}
}

func TestTokenRules_Allows_Specific(t *testing.T) {
	rules := AccessRules{
		AllowAllProviders: true,
		AllowedModels:     []ModelId{"openai/gpt-4", "anthropic/claude-3"},
	}

	if !rules.Allows("openai/gpt-4") {
		t.Error("should allow openai/gpt-4")
	}
	if !rules.Allows("anthropic/claude-3") {
		t.Error("should allow anthropic/claude-3")
	}
}

func TestTokenRules_Allows_Denied(t *testing.T) {
	rules := AccessRules{
		AllowAllProviders: true,
		AllowedModels:     []ModelId{"openai/gpt-4"},
	}

	if rules.Allows("anthropic/claude-3") {
		t.Error("should not allow anthropic/claude-3")
	}
}

func TestTokenRules_Allows_ProviderGate(t *testing.T) {
	rules := AccessRules{
		AllowedProviders: []string{"openai"},
		AllowedModels:    []ModelId{"openai/gpt-4"},
	}
	if !rules.Allows("openai/gpt-4") {
		t.Error("openai/gpt-4 should be allowed when provider matches")
	}
	if rules.Allows("anthropic/claude-3") {
		t.Error("anthropic should be denied by provider gate even if model matches provider")
	}
	rules2 := AccessRules{
		AllowAllProviders: true,
		AllowedModels:     []ModelId{"openai/gpt-4"},
	}
	if !rules2.Allows("openai/gpt-4") {
		t.Error("AllowAllProviders should bypass provider check")
	}
}

func TestTokenRules_Allows_Credential(t *testing.T) {
	rules := AccessRules{AllowAllCredentials: true}
	if !rules.AllowsCredential("openai", "any-id") {
		t.Error("AllowAllCredentials should allow")
	}
	rules2 := AccessRules{AllowedCredentials: []string{"cred-1", "cred-2"}}
	if !rules2.AllowsCredential("openai", "cred-1") {
		t.Error("cred-1 should be allowed")
	}
	if rules2.AllowsCredential("openai", "cred-3") {
		t.Error("cred-3 should be denied")
	}
}

func TestTokenRules_Allows_CredentialScopes(t *testing.T) {
	rules := AccessRules{
		CredentialScopes: []CredentialScope{
			{ProviderID: "openai", All: true},
			{ProviderID: "anthropic", CredentialIDs: []string{"cred-9"}},
		},
	}
	if !rules.AllowsCredential("openai", "future-key") {
		t.Error("provider scope All should cover future keys")
	}
	if !rules.AllowsCredential("anthropic", "cred-9") {
		t.Error("pinned scope key should be allowed")
	}
	if rules.AllowsCredential("anthropic", "cred-10") {
		t.Error("unpinned key of another provider should be denied")
	}
	if rules.AllowsCredential("groq", "cred-9") {
		t.Error("other provider should be denied")
	}
	// Scopes union with legacy flat fields.
	mixed := AccessRules{
		AllowedCredentials: []string{"legacy-1"},
		CredentialScopes:   []CredentialScope{{ProviderID: "openai", All: true}},
	}
	if !mixed.AllowsCredential("openai", "legacy-1") {
		t.Error("legacy flat entry should still allow")
	}
	if !mixed.AllowsCredential("openai", "new-key") {
		t.Error("scope should extend legacy entries")
	}
}

// ─────────────────────────────────────────────
// Credential Tests
// ─────────────────────────────────────────────

func TestCredential_IsExpired_NotExpired(t *testing.T) {
	future := time.Now().Add(1 * time.Hour)
	cred := &Credential{ExpiresAt: &future}
	if cred.IsExpired() {
		t.Error("credential should not be expired")
	}
}

func TestCredential_IsExpired_Expired(t *testing.T) {
	past := time.Now().Add(-1 * time.Hour)
	cred := &Credential{ExpiresAt: &past}
	if !cred.IsExpired() {
		t.Error("credential should be expired")
	}
}

// A provider that renews tokens refreshes a lapsed one on the next use: the
// credential stays usable.
func TestCredential_IsExpired_RenewableNeverExpires(t *testing.T) {
	past := time.Now().Add(-1 * time.Hour)
	cred := &Credential{ExpiresAt: &past, Renewable: true}
	if cred.IsExpired() {
		t.Error("a renewable credential past its token expiry counts as expired")
	}
}

func TestCredential_IsExpired_NoExpiry(t *testing.T) {
	cred := &Credential{ExpiresAt: nil}
	if cred.IsExpired() {
		t.Error("credential with no expiry should not be expired")
	}
}

func TestCredential_Priority_NeverUsed(t *testing.T) {
	cred := &Credential{LastUsedAt: nil}
	if cred.Priority() != 0 {
		t.Errorf("never used credential should have priority 0, got %d", cred.Priority())
	}
}

func TestCredential_Priority_Normal(t *testing.T) {
	now := time.Now()
	cred := &Credential{LastUsedAt: &now}
	if cred.Priority() != 1 {
		t.Errorf("normal credential should have priority 1, got %d", cred.Priority())
	}
}

func TestCredential_Priority_Expired(t *testing.T) {
	now := time.Now()
	past := time.Now().Add(-1 * time.Hour)
	cred := &Credential{
		LastUsedAt: &now,
		ExpiresAt:  &past,
	}
	if cred.Priority() != 2 {
		t.Errorf("expired credential should have priority 2, got %d", cred.Priority())
	}
}

func TestCredential_IncrementUsage_Success(t *testing.T) {
	cred := &Credential{}
	cred.IncrementUsage(true)

	if cred.RequestCount != 1 {
		t.Errorf("request count: got %d, want 1", cred.RequestCount)
	}
	if cred.SuccessCount != 1 {
		t.Errorf("success count: got %d, want 1", cred.SuccessCount)
	}
	if cred.FailureCount != 0 {
		t.Errorf("failure count: got %d, want 0", cred.FailureCount)
	}
	if cred.LastUsedAt == nil {
		t.Error("last used should be set")
	}
}

func TestCredential_IncrementUsage_Failure(t *testing.T) {
	cred := &Credential{}
	cred.IncrementUsage(false)

	if cred.RequestCount != 1 {
		t.Errorf("request count: got %d, want 1", cred.RequestCount)
	}
	if cred.SuccessCount != 0 {
		t.Errorf("success count: got %d, want 0", cred.SuccessCount)
	}
	if cred.FailureCount != 1 {
		t.Errorf("failure count: got %d, want 1", cred.FailureCount)
	}
	if cred.LastUsedAt == nil {
		t.Error("last used should be set")
	}
}

func TestCredential_ExpiresIn_Future(t *testing.T) {
	future := time.Now().Add(1 * time.Hour)
	cred := &Credential{ExpiresAt: &future}
	duration := cred.ExpiresIn()
	if duration <= 0 {
		t.Errorf("expires in should be positive, got %v", duration)
	}
}

func TestCredential_ExpiresIn_Past(t *testing.T) {
	past := time.Now().Add(-1 * time.Hour)
	cred := &Credential{ExpiresAt: &past}
	duration := cred.ExpiresIn()
	if duration >= 0 {
		t.Errorf("expires in should be negative, got %v", duration)
	}
}

func TestCredential_ExpiresIn_NoExpiry(t *testing.T) {
	cred := &Credential{ExpiresAt: nil}
	duration := cred.ExpiresIn()
	if duration != 0 {
		t.Errorf("expires in should be 0 for no expiry, got %v", duration)
	}
}

func TestParseProxyPoolRef(t *testing.T) {
	poolReference, err := ParseProxyPoolRef(nil)
	if err != nil || poolReference.Pool != "" {
		t.Fatalf("absent proxy: got %+v %v", poolReference, err)
	}
	poolReference, err = ParseProxyPoolRef(map[string]any{"proxy": map[string]any{"pool": "custom-1"}})
	if err != nil || poolReference.Pool != "custom-1" {
		t.Fatalf("named pool: got %+v %v", poolReference, err)
	}
	poolReference, err = ParseProxyPoolRef(map[string]any{"proxy": map[string]any{}})
	if err != nil || poolReference.Pool != "" {
		t.Fatalf("empty proxy section: got %+v %v", poolReference, err)
	}
	poolReference, err = ParseProxyPoolRef(map[string]any{"proxy": map[string]any{"pool": "auto"}})
	if err != nil || poolReference.Pool != DefaultProxyPool {
		t.Fatalf("auto pool: got %+v %v", poolReference, err)
	}
}

func TestModelInfo_ProbeEndpoint(t *testing.T) {
	cases := []struct {
		model ModelInfo
		want  string
	}{
		{ModelInfo{}, ProbeChat},
		{ModelInfo{Endpoints: []string{EndpointChatCompletions}, InputModalities: []string{"text", "image"}}, ProbeVision},
		{ModelInfo{Endpoints: []string{EndpointChatCompletions, EndpointAudioSpeech}}, ProbeChat},
		{ModelInfo{Endpoints: []string{EndpointAudioSpeech}}, ProbeSpeech},
		{ModelInfo{Endpoints: []string{EndpointEmbeddings}}, ProbeEmbeddings},
		{ModelInfo{Endpoints: []string{EndpointImagesGenerations}}, ProbeImage},
		{ModelInfo{Endpoints: []string{EndpointAudioTranscription}}, ProbeTranscription},
		{ModelInfo{Endpoints: []string{EndpointVideos}}, ProbeVideo},
		{ModelInfo{Endpoints: []string{EndpointModerations}}, ProbeChat},
	}
	for _, testCase := range cases {
		if got := testCase.model.ProbeEndpoint(); got != testCase.want {
			t.Errorf("endpoints %v, inputs %v: got %q, want %q", testCase.model.Endpoints, testCase.model.InputModalities, got, testCase.want)
		}
	}
}

func TestGrantTokenIDAndLogAttribute(t *testing.T) {
	var nilGrant *Grant
	if nilGrant.TokenID() != "" {
		t.Fatalf("nil Grant.TokenID = %q", nilGrant.TokenID())
	}
	if attr := nilGrant.LogAttribute(); attr.Key != "token_id" || attr.Value.String() != "" {
		t.Fatalf("nil Grant.LogAttribute = %+v", attr)
	}

	tokenGrant := (&RouterToken{ID: "tok-1"}).Grant()
	if tokenGrant.TokenID() != "tok-1" {
		t.Fatalf("token Grant.TokenID = %q", tokenGrant.TokenID())
	}
	if attr := tokenGrant.LogAttribute(); attr.Key != "token_id" || attr.Value.String() != "tok-1" {
		t.Fatalf("token Grant.LogAttribute = %+v", attr)
	}

	networkGrant := &Grant{Subject: GrantSubjectNetwork, SubjectID: "net-1"}
	if networkGrant.TokenID() != "" {
		t.Fatalf("network Grant.TokenID = %q", networkGrant.TokenID())
	}
	if attr := networkGrant.LogAttribute(); attr.Key != "network_id" || attr.Value.String() != "net-1" {
		t.Fatalf("network Grant.LogAttribute = %+v", attr)
	}
}
