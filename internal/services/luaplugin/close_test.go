package luaplugin

import (
	"context"
	"testing"
)

func TestCloseDropsReturnedState(t *testing.T) {
	service := newService(nil)
	installTestRecord(t, service, echoPlugin)
	meta := HandlerMeta{TypeKey: "echo", Model: "echo/echo-1"}
	if _, err := service.Complete(context.Background(), meta, chatRequest("hi")); err != nil {
		t.Fatalf("complete: %v", err)
	}
	service.Close()
	bucket := bucketKey(service.registry["echo"], "echo")
	if sb, ok := service.pool.Acquire(bucket); ok {
		sb.Close()
		t.Fatal("Close left an idle state in the pool")
	}
	if _, err := service.Complete(context.Background(), meta, chatRequest("again")); err == nil {
		t.Fatal("Complete succeeded after Close")
	}
}
