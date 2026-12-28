package network

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/healthcheck"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestSharesRefuseRouterManagedProviders(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	if err := node.providers.EnsureSeeded(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := node.providers.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("network-backed row: %v", err)
	}
	for _, providerID := range []string{provider.TypeVirtual, "kiro"} {
		_, err := node.service.CreateShare(ctx, created.ID, models.NetworkShareInput{ProviderID: providerID, AllModels: true, AllCredentials: true})
		if !errors.Is(err, apierrors.ErrProviderUnshareable) {
			t.Errorf("share of %s = %v, want unshareable", providerID, err)
		}
	}
}

func TestShareGrantAndCascades(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	instance, err := node.providers.Create(ctx, provider.CreateOptions{Name: "pool", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://upstream.example/v1"}})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	keep, err := node.creds.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "keep", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0001"}})
	if err != nil {
		t.Fatalf("add credential: %v", err)
	}
	drop, err := node.creds.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "drop", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0002"}})
	if err != nil {
		t.Fatalf("add credential: %v", err)
	}
	input := models.NetworkShareInput{ProviderID: instance.ID, Models: []string{"m1", "m1", " "}, CredentialIDs: []string{keep.ID, drop.ID}}
	share, err := node.service.CreateShare(ctx, created.ID, input)
	if err != nil {
		t.Fatalf("share: %v", err)
	}
	if _, err := node.service.CreateShare(ctx, created.ID, input); !errors.Is(err, apierrors.ErrAlreadyExists) {
		t.Fatalf("second share of one provider = %v, want already exists", err)
	}
	stored, err := node.service.store.share(ctx, created.ID, share.ID)
	if err != nil {
		t.Fatalf("load share: %v", err)
	}
	grant := shareGrant(created.ID, stored)
	if grant.Subject != models.GrantSubjectNetwork || grant.SubjectID != created.ID {
		t.Fatalf("grant subject = %+v", grant)
	}
	if !grant.Rules.Allows(models.ModelId(instance.ID+"/m1")) || grant.Rules.Allows(models.ModelId(instance.ID+"/m2")) {
		t.Fatal("grant does not narrow to the picked model")
	}
	if !grant.Rules.AllowsCredential(instance.ID, keep.ID) || grant.Rules.AllowsCredential(instance.ID, "other") {
		t.Fatal("grant does not narrow to the picked keys")
	}
	if err := node.creds.Delete(ctx, drop.ID); err != nil {
		t.Fatalf("delete credential: %v", err)
	}
	stored, err = node.service.store.share(ctx, created.ID, share.ID)
	if err != nil {
		t.Fatalf("reload share: %v", err)
	}
	if len(stored.credentials) != 1 || stored.credentials[0] != keep.ID {
		t.Fatalf("share keys after delete = %v, want only the kept key", stored.credentials)
	}
	if err := node.providers.Delete(ctx, instance.ID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if _, err := node.service.store.share(ctx, created.ID, share.ID); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("share after provider delete = %v, want not found", err)
	}
}

func TestShareValidationUpdateDeleteAndKeyCounting(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providers := provider.NewGorm(database)
	providers.RegisterGoAdapter(&generic.Adapter{})
	credentials := credential.NewGorm(database, providers)
	modelInfo := modelinfo.NewGorm(database, providers, credentials, time.Hour)
	health := healthcheck.NewGormService(database, nil, credentials)
	reader := &fakeMeters{}
	service := New(Dependencies{
		Database:      database,
		Providers:     providers,
		Credentials:   credentials,
		Health:        health,
		ModelInfo:     modelInfo,
		Meters:        reader,
		RouterVersion: "test",
	})
	if err := service.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(service.Stop)

	created, err := service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	instance, err := providers.Create(ctx, provider.CreateOptions{Name: "pool", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://upstream.example/v1"}})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	other, err := providers.Create(ctx, provider.CreateOptions{Name: "other", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://other.example/v1"}})
	if err != nil {
		t.Fatalf("create other provider: %v", err)
	}
	foreignCred, err := credentials.Add(ctx, credential.AddOptions{ProviderID: other.ID, Label: "foreign", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0099"}})
	if err != nil {
		t.Fatalf("add foreign cred: %v", err)
	}

	invalidInputs := []models.NetworkShareInput{
		{ProviderID: "  "},
		{ProviderID: "custom:missing"},
		{ProviderID: instance.ID, AllModels: true, AllCredentials: true, MaxConcurrent: -1},
		{ProviderID: instance.ID, AllModels: false, Models: []string{" "}, AllCredentials: true},
		{ProviderID: instance.ID, AllModels: true, AllCredentials: false, CredentialIDs: []string{foreignCred.ID}},
		{ProviderID: instance.ID, AllModels: true, AllCredentials: false},
	}
	for index, input := range invalidInputs {
		if _, err := service.CreateShare(ctx, created.ID, input); err == nil {
			t.Errorf("invalid input %d succeeded, want error", index)
		}
	}

	healthy, err := credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "healthy", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0010"}})
	if err != nil {
		t.Fatalf("add healthy: %v", err)
	}
	disabled, err := credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "disabled", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0011"}})
	if err != nil {
		t.Fatalf("add disabled: %v", err)
	}
	disabledFlag := true
	if err := credentials.UpdateDetails(ctx, disabled.ID, nil, &disabledFlag, nil); err != nil {
		t.Fatalf("disable cred: %v", err)
	}
	blocked, err := credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "blocked", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0012"}})
	if err != nil {
		t.Fatalf("add blocked: %v", err)
	}
	until := time.Now().Add(time.Hour)
	reader.setClosure(blocked.ID, &luaplugin.Closure{Reason: "rate limited", Until: until})
	unhealthy, err := credentials.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "unhealthy", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0013"}})
	if err != nil {
		t.Fatalf("add unhealthy: %v", err)
	}
	if err := health.Stamp(ctx, unhealthy.ID, luaplugin.TestUnhealthy); err != nil {
		t.Fatalf("stamp unhealthy: %v", err)
	}

	createdShare, err := service.CreateShare(ctx, created.ID, models.NetworkShareInput{
		ProviderID:     instance.ID,
		AllModels:      true,
		AllCredentials: true,
		MaxConcurrent:  2,
	})
	if err != nil {
		t.Fatalf("create share: %v", err)
	}
	if createdShare.TotalKeys != 4 {
		t.Fatalf("total keys = %d, want 4", createdShare.TotalKeys)
	}
	storedShare, err := service.store.share(ctx, created.ID, createdShare.ID)
	if err != nil {
		t.Fatalf("read share: %v", err)
	}
	if usable, err := service.usableKeys(ctx, instance, storedShare); err != nil || len(usable) != 1 {
		t.Fatalf("usable keys = %v, err=%v, want 1", usable, err)
	}
	// Peers still see an offer that is out of quota, with its reset. A blocked
	// key has none to show.
	reader.closures[healthy.ID] = &luaplugin.Closure{Meter: "daily", Reason: "Daily requests", Until: until}
	if usable, err := service.usableKeys(ctx, instance, storedShare); err != nil || len(usable) != 1 || usable[0] != healthy.ID {
		t.Fatalf("keys out of quota = %v, err=%v, want the exhausted key", usable, err)
	}

	updatedShare, err := service.UpdateShare(ctx, created.ID, createdShare.ID, models.NetworkShareInput{
		ProviderID:    other.ID, // ignored; provider never changes
		Models:        []string{"m1"},
		CredentialIDs: []string{healthy.ID, healthy.ID},
		MaxConcurrent: 5,
	})
	if err != nil {
		t.Fatalf("update share: %v", err)
	}
	if updatedShare.ProviderID != instance.ID || updatedShare.MaxConcurrent != 5 || len(updatedShare.Models) != 1 || len(updatedShare.CredentialIDs) != 1 {
		t.Fatalf("updatedShare = %+v", updatedShare)
	}
	if _, err := service.UpdateShare(ctx, created.ID, "missing-share", models.NetworkShareInput{AllModels: true, AllCredentials: true}); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("update missing share = %v, want ErrNotFound", err)
	}
	if runtime := service.runtime(created.ID); runtime != nil {
		runtime.mutex.Lock()
		runtime.shareServed[createdShare.ID] = 3
		runtime.mutex.Unlock()
	}
	if err := service.DeleteShare(ctx, created.ID, createdShare.ID); err != nil {
		t.Fatalf("delete share: %v", err)
	}
	if runtime := service.runtime(created.ID); runtime != nil {
		runtime.mutex.RLock()
		_, kept := runtime.shareServed[createdShare.ID]
		runtime.mutex.RUnlock()
		if kept {
			t.Fatal("shareServed keeps a deleted share")
		}
	}
	if err := service.DeleteShare(ctx, created.ID, createdShare.ID); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("delete missing share = %v, want ErrNotFound", err)
	}
}
