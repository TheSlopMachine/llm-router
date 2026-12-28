package proxypool

import "testing"

func TestForgetProviderDropsLastExit(t *testing.T) {
	service := setupRouterTestService(t)
	parks := service.ensureRouterState().parks
	parks.mu.Lock()
	parks.lastExits["provider-a"] = "http://exit.example:8080"
	parks.mu.Unlock()
	service.ForgetProvider("provider-a")
	parks.mu.Lock()
	_, kept := parks.lastExits["provider-a"]
	parks.mu.Unlock()
	if kept {
		t.Fatal("lastExits keeps a removed provider")
	}
}
