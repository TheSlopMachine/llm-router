package luaplugin

import (
	"context"
	"fmt"
	"testing"
)

func TestParseManifestDoesNotKeepCompileCache(t *testing.T) {
	before := compileCacheLen()
	source := pluginSource("test/preview-a", "1.0.0", "previewa")
	if _, err := ParseManifest([]byte(source)); err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if compileCacheLen() != before {
		t.Fatalf("ParseManifest left %d cache entries, want %d", compileCacheLen(), before)
	}
}

func TestPreviewDropsCompileCacheOfUniqueSource(t *testing.T) {
	service := newService(nil)
	before := compileCacheLen()
	for i := 0; i < 3; i++ {
		source := pluginSource(fmt.Sprintf("test/preview-%d", i), "1.0.0", fmt.Sprintf("preview%d", i))
		if _, err := service.Preview(context.Background(), InstallRequest{Source: []byte(source)}); err != nil {
			t.Fatalf("preview %d: %v", i, err)
		}
	}
	if compileCacheLen() != before {
		t.Fatalf("unique previews left %d cache entries, want %d", compileCacheLen(), before)
	}
}

func TestDropProgramsDropsUnreferencedCompileCache(t *testing.T) {
	service := newService(nil)
	record := installTestRecord(t, service, echoPlugin)
	if _, err := service.programFor(record); err != nil {
		t.Fatalf("programFor: %v", err)
	}
	held := compileCacheLen()
	if held == 0 {
		t.Fatal("live program left no compile cache entry")
	}
	service.dropPrograms(record.ID)
	if compileCacheLen() >= held {
		t.Fatalf("dropPrograms kept %d cache entries, had %d", compileCacheLen(), held)
	}
}

func TestEmbeddedCompileCacheSurvivesDrop(t *testing.T) {
	if _, err := compileSource("@router/keep.lua", []byte("return 1")); err != nil {
		t.Fatalf("compile embedded: %v", err)
	}
	service := newService(nil)
	service.dropPrograms("missing")
	key := compileCacheKey("@router/keep.lua", []byte("return 1"))
	if _, ok := compileCache.Load(key); !ok {
		t.Fatal("embedded @router chunk left the cache")
	}
}

func TestRepeatedPreviewKeepsCompileCacheFlat(t *testing.T) {
	service := newService(nil)
	source := pluginSource("test/preview-same", "1.0.0", "previewsame")
	if _, err := service.Preview(context.Background(), InstallRequest{Source: []byte(source)}); err != nil {
		t.Fatalf("first preview: %v", err)
	}
	afterFirst := compileCacheLen()
	if _, err := service.Preview(context.Background(), InstallRequest{Source: []byte(source)}); err != nil {
		t.Fatalf("second preview: %v", err)
	}
	if compileCacheLen() != afterFirst {
		t.Fatalf("repeated preview changed cache from %d to %d", afterFirst, compileCacheLen())
	}
}
