package network

import (
	"context"
	"errors"
	"testing"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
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
	for _, providerID := range []string{provider.TypeVirtual, created.ProviderID} {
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
