package ranking

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestRefreshTracksChangesByHash(t *testing.T) {
	csv := "rank,id,name,openrouter_id,hf_id\n1,m1,Model One,org/m1,org/m1\n"
	csvChanged := "rank,id,name,openrouter_id,hf_id\n1,m2,Model Two,org/m2,org/m2\n"
	var current atomic.Value
	current.Store(csv)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(current.Load().(string)))
	}))
	t.Cleanup(server.Close)

	service, _ := openService(t, nil)
	service.url = server.URL
	service.client = server.Client()

	var changes int
	service.OnChange(func(context.Context) { changes++ })

	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if changes != 1 {
		t.Fatalf("expected 1 change after first refresh, got %d", changes)
	}
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if changes != 1 {
		t.Fatalf("expected no change on identical payload, got %d", changes)
	}
	current.Store(csvChanged)
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	if changes != 2 {
		t.Fatalf("expected 2 changes after payload update, got %d", changes)
	}
}
