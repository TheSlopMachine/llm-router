package virtual

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const rankingFixture = "rank,id,name,openrouter_id,hf_id\n1,gemini-4-hydrogen,Gemini 4 Hydrogen,google/gemini-4-hydrogen,\n2,gpt-4o,GPT-4o,openai/gpt-4o,\n"

func memberIDs(virtualModel *models.VirtualModel) []string {
	identifiers := make([]string, 0, len(virtualModel.Models))
	for _, entry := range virtualModel.Models {
		identifiers = append(identifiers, string(entry.ModelID))
	}
	return identifiers
}

func TestAutoSortOrdersMembersByRank(t *testing.T) {
	_, database, ctx := setupGormVirtual(t)
	providerService := provider.NewGorm(database)
	modelInfoService := modelinfo.NewGorm(database, providerService, credential.NewGorm(database, providerService), time.Hour)
	modelInfoService.SetRanking(testutil.LoadRanking(t, database, rankingFixture))
	anchored := []models.ModelInfo{{Name: "anchored", Rank: &models.RankAnchor{Before: "gpt-4o"}}}
	if err := modelInfoService.PutSnapshot(ctx, "demo", anchored, time.Now()); err != nil {
		t.Fatalf("store catalog: %v", err)
	}
	service := NewGorm(database, providerService, modelInfoService)
	members := []string{"demo/unknown-a", "other/gpt-4o", "demo/anchored", "demo/gemini-4-hydrogen", "demo/unknown-b"}

	sorted := gormVirtualModel("Sorted", members...)
	sorted.AutoSort = true
	if err := service.Create(ctx, sorted); err != nil {
		t.Fatalf("create sorted: %v", err)
	}
	byHand := gormVirtualModel("By Hand", members...)
	if err := service.Create(ctx, byHand); err != nil {
		t.Fatalf("create by hand: %v", err)
	}

	want := []string{"demo/gemini-4-hydrogen", "demo/anchored", "other/gpt-4o", "demo/unknown-a", "demo/unknown-b"}
	fetched, err := service.Get(ctx, sorted.ID)
	if err != nil {
		t.Fatalf("get sorted: %v", err)
	}
	if got := memberIDs(fetched); !slices.Equal(got, want) {
		t.Fatalf("sorted members = %v, want %v", got, want)
	}
	all, err := service.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, listed := range all {
		wantListed := want
		if !listed.AutoSort {
			wantListed = members
		}
		if got := memberIDs(listed); !slices.Equal(got, wantListed) {
			t.Fatalf("%s members = %v, want %v", listed.ID, got, wantListed)
		}
	}
}

func TestProviderSortSwitchOrdersManagedMembers(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	providerService := provider.NewGorm(database)
	providerService.RegisterGoAdapter(testutil.NewMockAdapter("demo").WithModelInfos([]models.ModelInfo{
		{Name: "alpha-chat", Endpoints: []string{models.EndpointChatCompletions}},
		{Name: "gpt-4o", Endpoints: []string{models.EndpointChatCompletions}},
		{Name: "gemini-4-hydrogen", Endpoints: []string{models.EndpointChatCompletions}},
		{Name: "alias", Endpoints: []string{models.EndpointChatCompletions}, Rank: &models.RankAnchor{Like: "gemini-4-hydrogen"}},
	}))
	if _, err := providerService.Create(ctx, provider.CreateOptions{Name: "Demo", TypeKey: "demo"}); err != nil {
		t.Fatalf("seed demo provider: %v", err)
	}
	modelInfoService := modelinfo.NewGorm(database, providerService, credential.NewGorm(database, providerService), time.Hour)
	modelInfoService.SetRanking(testutil.LoadRanking(t, database, rankingFixture))
	if _, err := modelInfoService.GetModelInfos(ctx, "demo"); err != nil {
		t.Fatalf("warm model cache: %v", err)
	}
	service := NewGorm(database, providerService, modelInfoService)
	switchVirtualOn(t, service, "demo")

	groups, err := service.SyncProviderModels(ctx, "demo")
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	chat := groupByEndpoint(groups)["chat"]
	if want := []string{"gemini-4-hydrogen", "alias", "gpt-4o", "alpha-chat"}; !slices.Equal(chat.Models, want) {
		t.Fatalf("sorted members = %v, want %v", chat.Models, want)
	}
	if want := []string{"demo/gemini-4-hydrogen", "demo/alias", "demo/gpt-4o", "demo/alpha-chat"}; !slices.Equal(memberIDs(chat.Virtual), want) {
		t.Fatalf("stored members = %v, want %v", memberIDs(chat.Virtual), want)
	}

	if _, err := providerService.Update(ctx, "demo", provider.UpdateOptions{Name: "Demo", Config: map[string]any{provider.SortModelsKey: false}}); err != nil {
		t.Fatalf("switch sorting off: %v", err)
	}
	groups, err = service.SyncProviderModels(ctx, "demo")
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if got := groupByEndpoint(groups)["chat"].Models; got[0] != "alpha-chat" {
		t.Fatalf("members with sorting off = %v, want the provider's order", got)
	}
}
