package generic

import "testing"

func TestForgetProviderDropsStickyCredential(t *testing.T) {
	adapter := &Adapter{}
	adapter.rememberCredential(nil, "custom-a", "cred-1")
	adapter.ForgetProvider("custom-a")
	adapter.stickyMutex.RLock()
	_, kept := adapter.stickyCredentials["custom-a"]
	adapter.stickyMutex.RUnlock()
	if kept {
		t.Fatal("sticky credential remains after provider delete")
	}
}
