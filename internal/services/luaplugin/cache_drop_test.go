package luaplugin

import (
	"testing"
	"time"
)

func TestFinishAndForgetDoNotRecreateDroppedCache(t *testing.T) {
	caches := newPluginCaches(time.Now)
	_, _, own := caches.lookup("plugin", "key")
	if own == nil {
		t.Fatal("lookup did not start a computation")
	}
	caches.drop("plugin")
	caches.finish("plugin", "key", own, []byte(`"kept"`), time.Minute)
	caches.forget("plugin", "key")
	caches.mutex.Lock()
	_, exists := caches.caches["plugin"]
	caches.mutex.Unlock()
	if exists {
		t.Fatal("finish or forget recreated a dropped plugin cache")
	}
	select {
	case <-own.done:
	default:
		t.Fatal("finish after drop did not wake waiters")
	}
}
