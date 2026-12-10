package httpclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

func TestNewRefusesLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := New(2 * time.Second)
	_, err := client.Get(server.URL)
	if !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("loopback fetch must block, got %v", err)
	}
}
