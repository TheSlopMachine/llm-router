package luaplugin

import (
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestValidateChatLimits(t *testing.T) {
	limited := []models.ModelInfo{{Name: "classifier", Streaming: new(bool), MaxMessages: 1}}
	plain := []models.ModelInfo{{Name: "chat"}}
	if err := validateChatLimits("2.2.0", limited); err == nil || !strings.Contains(err.Error(), "2.3.0") {
		t.Fatalf("chat limits under 2.2.0 must fail naming 2.3.0, got %v", err)
	}
	if err := validateChatLimits("2.3.0", limited); err != nil {
		t.Fatalf("chat limits under 2.3.0: %v", err)
	}
	if err := validateChatLimits("2.2.0", plain); err != nil {
		t.Fatalf("cards without chat limits under 2.2.0: %v", err)
	}
	if err := validateChatLimits("2.3.0", []models.ModelInfo{{Name: "broken", MaxMessages: -1}}); err == nil {
		t.Fatal("negative max_messages must fail")
	}
}

func TestParseSemVerAcceptsMinorOnly(t *testing.T) {
	cases := []struct {
		in              string
		maj, min, patch int
	}{
		{"2.0.0", 2, 0, 0},
		{"2.0", 2, 0, 0},
		{"v2.0.0", 2, 0, 0},
		{"v2.0", 2, 0, 0},
		{"1.1", 1, 1, 0},
		{"v2.3", 2, 3, 0},
		{"1.1.0", 1, 1, 0},
		{"0.0.7", 0, 0, 7},
		{" 1.2 ", 1, 2, 0},
	}
	for _, tc := range cases {
		got, err := ParseSemVer(tc.in)
		if err != nil {
			t.Errorf("ParseSemVer(%q): %v", tc.in, err)
			continue
		}
		if got.Major != tc.maj || got.Minor != tc.min || got.Patch != tc.patch {
			t.Errorf("ParseSemVer(%q) = %d.%d.%d, want %d.%d.%d",
				tc.in, got.Major, got.Minor, got.Patch, tc.maj, tc.min, tc.patch)
		}
	}
}

func TestParseSemVerRejects(t *testing.T) {
	for _, in := range []string{"", "1", "2", "a.b.c", "1.2.3.4", "1.-2", "1.x", "02.0.0", "2.00.0", "2. 0.0"} {
		if _, err := ParseSemVer(in); err == nil {
			t.Errorf("ParseSemVer(%q) must error", in)
		} else if !strings.Contains(err.Error(), "MAJOR.MINOR") && !strings.Contains(err.Error(), "numeric") {
			t.Errorf("ParseSemVer(%q) error must name the format: %v", in, err)
		}
	}
}

func TestCompareVersionsMinorOnly(t *testing.T) {
	cmp, err := CompareVersions("1.1", "1.1.0")
	if err != nil || cmp != 0 {
		t.Errorf("1.1 vs 1.1.0: got %d %v", cmp, err)
	}
	cmp, err = CompareVersions("1.1", "1.2")
	if err != nil || cmp >= 0 {
		t.Errorf("1.1 vs 1.2: got %d %v", cmp, err)
	}
}

func TestParseManifestRequiresPluginAPI(t *testing.T) {
	// Missing @plugin_api: precise missing-tag error.
	missing := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @allow_host example.com
`
	if _, err := ParseManifest([]byte(missing)); err == nil ||
		!strings.Contains(err.Error(), `missing required manifest tag "@plugin_api"`) {
		t.Fatalf("missing API must report the tag, got: %v", err)
	}

	// Malformed @plugin_api: precise invalid error.
	malformed := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api old
--- @allow_host example.com
`
	if _, err := ParseManifest([]byte(malformed)); err == nil ||
		!strings.Contains(err.Error(), "invalid @plugin_api") {
		t.Fatalf("malformed API must report invalid, got: %v", err)
	}

	// Duplicated @plugin_api: precise duplicate error.
	dupe := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com
`
	if _, err := ParseManifest([]byte(dupe)); err == nil ||
		!strings.Contains(err.Error(), "duplicate manifest tag") {
		t.Fatalf("duplicated tag must report duplicate, got: %v", err)
	}

	// Current API with a field defect: the field error, never the API error.
	current := `--- @plugin P
--- @author a
--- @version 1.0.0
--- @plugin_api 2.0.0
--- @allow_host bad/host
`
	if _, err := ParseManifest([]byte(current)); err == nil ||
		strings.Contains(err.Error(), "@plugin_api") {
		t.Fatalf("current API must report the field defect, got: %v", err)
	}
}

// TestParseManifestSubdomainWildcard pins that "*.domain" needs the 2.1
// contract and never marks the plugin unsafe.
func TestParseManifestSubdomainWildcard(t *testing.T) {
	manifestFor := func(api, host string) string {
		return "--- @plugin P\n--- @author a\n--- @version 1.0.0\n--- @plugin_api " + api + "\n--- @allow_host chat.example.com\n--- @allow_host " + host + "\n"
	}
	manifest, err := ParseManifest([]byte(manifestFor("2.1.0", "*.cdn.example.com")))
	if err != nil {
		t.Fatalf("2.1 manifest with a subdomain wildcard = %v", err)
	}
	if manifest.Unsafe {
		t.Fatal("a subdomain wildcard marks the plugin unsafe")
	}
	if _, err := ParseManifest([]byte(manifestFor("2.0.0", "*.cdn.example.com"))); err == nil || !strings.Contains(err.Error(), "@plugin_api 2.1.0") {
		t.Fatalf("2.0 manifest with a subdomain wildcard = %v, want the contract error", err)
	}
	for _, host := range []string{"*.com", "a.*.example.com"} {
		if _, err := ParseManifest([]byte(manifestFor("2.1.0", host))); err == nil {
			t.Errorf("@allow_host %s is accepted", host)
		}
	}
}
