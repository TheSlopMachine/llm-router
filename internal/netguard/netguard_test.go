package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"testing"
)

func TestIsPublicAddress(t *testing.T) {
	cases := map[string]bool{
		"93.184.216.34":    true,
		"192.0.2.1":        false,
		"198.51.100.1":     false,
		"203.0.113.7":      false,
		"2001:db8::1":      false,
		"8.8.8.8":          true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"10.1.2.3":         false,
		"172.16.0.1":       false,
		"192.168.1.1":      false,
		"169.254.169.254":  false,
		"100.64.0.1":       false,
		"0.0.0.0":          false,
		"198.18.0.1":       false,
		"224.0.0.1":        false,
		"240.0.0.1":        false,
		"::1":              false,
		"fe80::1":          false,
		"fc00::1":          false,
		"::ffff:127.0.0.1": false,
		"64:ff9b::7f00:1":  false,
		"64:ff9b:1::1":     false,
		"100::1":           false,
		"192.0.0.1":        false,
		"0.1.2.3":          false,
		"2001::1":          false,
		"2001:2::1":        false,
		"2002:7f00:1::":    false,
		"fec0::1":          false,
	}
	for literal, want := range cases {
		if got := IsPublicAddress(netip.MustParseAddr(literal)); got != want {
			t.Errorf("IsPublicAddress(%s) = %v, want %v", literal, got, want)
		}
	}
}

type staticResolver map[string][]net.IP

func (r staticResolver) LookupIP(_ context.Context, _ string, host string) ([]net.IP, error) {
	if ips, ok := r[host]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func TestResolvePublicRejectsPrivateAnswers(t *testing.T) {
	resolver := staticResolver{
		"rebind.example": {net.ParseIP("127.0.0.1")},
		"mixed.example":  {net.ParseIP("10.0.0.1"), net.ParseIP("93.184.216.34")},
	}
	if _, err := ResolvePublic(context.Background(), resolver, "rebind.example", false); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("private-only answer must block, got %v", err)
	}
	ip, err := ResolvePublic(context.Background(), resolver, "mixed.example", false)
	if err != nil || ip.String() != "93.184.216.34" {
		t.Fatalf("mixed answer must pick the public address, got %v %v", ip, err)
	}
	if _, err := ResolvePublic(context.Background(), resolver, "localhost", false); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("localhost must block before resolution, got %v", err)
	}
}

func TestCheckURL(t *testing.T) {
	for raw, wantError := range map[string]bool{
		"https://example.com/audio.mp3": false,
		"http://127.0.0.1:38082/api":    true,
		"http://[::1]/":                 true,
		"file:///etc/passwd":            true,
		"http://router.local/":          true,
	} {
		parsed, _ := url.Parse(raw)
		if err := CheckURL(parsed); (err != nil) != wantError {
			t.Errorf("CheckURL(%s) error = %v, want error %v", raw, err, wantError)
		}
	}
}

func TestHostAllowListSubdomainWildcard(t *testing.T) {
	list := NewHostAllowList([]string{"*.tdum.alibaba.com", "api.example.com"})
	cases := map[string]bool{
		"7niwba.tdum.alibaba.com":   true,
		"a.b.tdum.alibaba.com:443":  true,
		"ECHFAX.TDUM.ALIBABA.COM.":  true,
		"tdum.alibaba.com":          false,
		"xtdum.alibaba.com":         false,
		"alibaba.com":               false,
		"tdum.alibaba.com.evil.com": false,
		"api.example.com":           true,
		"sub.api.example.com":       false,
		"8.8.8.8":                   false,
	}
	for host, want := range cases {
		if err := list.Check(host); (err == nil) != want {
			t.Errorf("Check(%q) error = %v, want allowed %v", host, err, want)
		}
	}
}

func TestValidateAllowHost(t *testing.T) {
	for _, valid := range []string{"*", "api.example.com", "localhost", "*.tdum.alibaba.com", "*.example.com"} {
		if err := ValidateAllowHost(valid); err != nil {
			t.Errorf("ValidateAllowHost(%q) = %v, want valid", valid, err)
		}
	}
	for _, invalid := range []string{"", "*.com", "*.", "**.example.com", "a.*.example.com", "*example.com", "example.com/path", "example.com:443", "exa mple.com", "example..com", "*.*.example.com"} {
		if err := ValidateAllowHost(invalid); err == nil {
			t.Errorf("ValidateAllowHost(%q) succeeds, want an error", invalid)
		}
	}
}

func TestHostAllowList(t *testing.T) {
	listed := NewHostAllowList([]string{"API.example.com", " registry.npmjs.org "})
	cases := map[string]bool{
		"api.example.com":         true,
		"api.example.com:443":     true,
		"API.EXAMPLE.COM.":        true,
		"registry.npmjs.org":      true,
		"other.example.com":       false,
		"8.8.8.8":                 false,
		"":                        false,
		"[2606:4700::1111]:443":   false,
		"sub.api.example.com":     false,
		"registry.npmjs.org:8080": true,
	}
	for host, want := range cases {
		if err := listed.Check(host); (err == nil) != want {
			t.Errorf("listed.Check(%q) error = %v, want allowed %v", host, err, want)
		}
	}
	wildcard := NewHostAllowList([]string{"*"})
	wildcardCases := map[string]bool{
		"anything.example.com": true,
		"8.8.8.8":              true,
		"10.0.0.1":             false,
		"127.0.0.1:80":         false,
		"[::1]:80":             false,
	}
	for host, want := range wildcardCases {
		if err := wildcard.Check(host); (err == nil) != want {
			t.Errorf("wildcard.Check(%q) error = %v, want allowed %v", host, err, want)
		}
	}
	if err := listed.Check("other.example.com"); !errors.Is(err, ErrHostNotAllowed) {
		t.Errorf("unlisted host error = %v, want ErrHostNotAllowed", err)
	}
	if err := wildcard.Check("10.0.0.1"); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("private literal error = %v, want ErrBlockedAddress", err)
	}
}
