package network

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// fakeMeters answers with fixed readings and notes the keys it was asked for.
type fakeMeters struct {
	mu       sync.Mutex
	readings map[string]meters.Capacity
	// closures close whole keys, by credential.
	closures map[string]*luaplugin.Closure
	keys     []string
}

func (fake *fakeMeters) Closed(_, credentialID, _, _ string) *luaplugin.Closure {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.closures[credentialID]
}

func (fake *fakeMeters) setClosure(credentialID string, closure *luaplugin.Closure) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.closures == nil {
		fake.closures = map[string]*luaplugin.Closure{}
	}
	fake.closures[credentialID] = closure
}

func (fake *fakeMeters) Capacity(_ context.Context, _ string, credentialIDs []string, modelGroups map[string]string) (map[string]meters.Capacity, error) {
	fake.mu.Lock()
	fake.keys = append([]string(nil), credentialIDs...)
	fake.mu.Unlock()
	output := map[string]meters.Capacity{}
	for model := range modelGroups {
		if reading, ok := fake.readings[model]; ok {
			output[model] = reading
		}
	}
	return output, nil
}

func (fake *fakeMeters) lastKeys() []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]string(nil), fake.keys...)
}

func TestOffersCarryCapacityWithoutKeys(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	ctx := context.Background()
	resetsAt := time.Now().Add(time.Hour)
	reader := &fakeMeters{readings: map[string]meters.Capacity{"model": {Fraction: 0.421, ResetsAt: &resetsAt}}}
	node.service.meters = reader
	created, err := node.service.Create(ctx, models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	node.share(t, created.ID, "pool", "model", 0)
	offers, _, err := node.service.runtime(created.ID).buildOffers(ctx)
	if err != nil || len(offers) != 1 {
		t.Fatalf("offers = %+v, %v", offers, err)
	}
	capacity := capacityOf(offers[0].Capacity, "model")
	if capacity == nil || capacity.Remaining != 0.43 || capacity.Exhausted || !capacity.ResetsAt.Equal(resetsAt.UTC().Truncate(time.Second)) {
		t.Fatalf("capacity = %+v", capacity)
	}
	if keys := reader.lastKeys(); len(keys) != 1 {
		t.Fatalf("keys = %v, want the usable key", keys)
	}
	body, err := json.Marshal(offers[0].Capacity)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var fields map[string]map[string]any
	if err := json.Unmarshal(body, &fields); err != nil || len(fields["model"]) != 2 {
		t.Fatalf("wire form = %s, want only remaining and resets_at", body)
	}
}

func TestFoldCapacityJoinsEqualModels(t *testing.T) {
	first, second := time.Unix(100, 0), time.Unix(100, 0)
	equal := map[string]Capacity{"a": {Remaining: 0.5, ResetsAt: &first}, "b": {Remaining: 0.5, ResetsAt: &second}}
	folded := foldCapacity(equal, 2)
	if len(folded) != 1 || capacityOf(folded, "anything").Remaining != 0.5 {
		t.Fatalf("folded = %+v", folded)
	}
	if kept := foldCapacity(equal, 3); len(kept) != 2 || capacityOf(kept, "c") != nil {
		t.Fatalf("a model without readings must stay unlimited: %+v", kept)
	}
	equal["b"] = Capacity{Remaining: 0.6, ResetsAt: &second}
	if kept := foldCapacity(equal, 2); len(kept) != 2 {
		t.Fatalf("different entries folded: %+v", kept)
	}
}

func TestRankPrefersOffersWithCapacity(t *testing.T) {
	service := &Service{}
	future, past := time.Now().Add(time.Hour), time.Now().Add(-time.Minute)
	low := candidate{nodeID: "low", offer: Offer{ProviderID: "p", Weight: 1}, capacity: &Capacity{Remaining: 0.1, ResetsAt: &future}}
	full := candidate{nodeID: "full", offer: Offer{ProviderID: "p", Weight: 1}}
	for range 20 {
		if ranked := service.rank([]candidate{low, full}); ranked[0].nodeID != "full" {
			t.Fatalf("ranked = %+v, want the offer with more left first", ranked)
		}
	}
	if share := (&Capacity{Remaining: 0, ResetsAt: &past}).share(time.Now()); share != 1 {
		t.Fatalf("share after the reset = %v, want 1", share)
	}
	if share := (&Capacity{Remaining: 0}).share(time.Now()); share != lowestCapacity {
		t.Fatalf("share at zero = %v, want %v", share, lowestCapacity)
	}
}

// An exhausted local leg leaves the pool while a peer can serve, and runs
// when nothing else can.
func TestRunKeepsExhaustedLocalLegAsLastResort(t *testing.T) {
	node := newTestNode(t, "alpha", false)
	resetsAt := time.Now().Add(time.Hour)
	node.service.meters = &fakeMeters{readings: map[string]meters.Capacity{"m": {Exhausted: true, ResetsAt: &resetsAt}}}
	ran := false
	err := node.service.Run(context.Background(), "custom:pool", "m", &LocalLeg{Weight: 1, Credentials: []string{"key"}}, func(_ context.Context, target Target) (Next, error) {
		ran = target.Local
		return Next{}, nil
	})
	if err != nil || !ran {
		t.Fatalf("ran = %v, err = %v", ran, err)
	}
}
