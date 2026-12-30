// Package netguard owns the outbound-address policy: which destinations the
// router may dial on behalf of untrusted input (client-supplied URLs, plugin
// requests, third-party proxy feeds). Every outbound path that dials a
// caller-chosen host goes through this package, so the blocked ranges exist
// in one place only.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// ErrBlockedAddress reports a destination outside the public unicast space.
var ErrBlockedAddress = errors.New("destination address is not public")

// sharedAddressSpace is the carrier-grade NAT range (RFC 6598). netip has no
// predicate for it.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// reservedPrefixes never host a public endpoint: this-network, IETF protocol
// assignments, documentation/TEST-NET ranges, benchmarking, IPv4 reserved,
// NAT64 (well-known and local-use), Teredo, BMWG, discard-only, deprecated
// site-local, and 6to4.
var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// IsPublicAddress reports whether address is a globally routable unicast
// address. IPv4-mapped IPv6 addresses are unmapped first.
func IsPublicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsValid() || !address.IsGlobalUnicast() {
		return false
	}
	if address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() ||
		address.IsLinkLocalMulticast() || address.IsInterfaceLocalMulticast() ||
		address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	if sharedAddressSpace.Contains(address) {
		return false
	}
	for _, prefix := range reservedPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

// IsPublicIP is IsPublicAddress for net.IP values.
func IsPublicIP(ip net.IP) bool {
	address, ok := netip.AddrFromSlice(ip)
	return ok && IsPublicAddress(address)
}

// IsLocalHostname reports hostnames that name the local machine or a local
// zone. They are refused before resolution: their answers are host-defined.
func IsLocalHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// PublicHostLiteral classifies host without DNS: literal reports whether host
// is an IP literal, public whether that literal (or, for hostnames, the name
// itself) may be dialed. Hostnames still need ResolvePublic at dial time.
func PublicHostLiteral(host string) (literal bool, public bool) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if address, err := netip.ParseAddr(host); err == nil {
		return true, IsPublicAddress(address)
	}
	return false, host != "" && !IsLocalHostname(host)
}

// HostAllowList is a plugin @allow_host list: bare hostnames, subdomain
// wildcards ("*.example.com" matches every name below example.com, not
// example.com itself), or "*" for any public destination. The
// public-address policy applies under "*" too.
type HostAllowList struct {
	hosts    map[string]bool
	suffixes []string
	wildcard bool
}

// subdomainPrefix starts a subdomain wildcard entry.
const subdomainPrefix = "*."

// NewHostAllowList builds the matcher from @allow_host values.
func NewHostAllowList(hosts []string) HostAllowList {
	list := HostAllowList{hosts: map[string]bool{}}
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		switch {
		case host == "*":
			list.wildcard = true
		case strings.HasPrefix(host, subdomainPrefix):
			list.suffixes = append(list.suffixes, host[1:])
		case host != "":
			list.hosts[host] = true
		}
	}
	return list
}

// IsSubdomainWildcard reports an @allow_host value of the form
// "*.example.com".
func IsSubdomainWildcard(host string) bool {
	return strings.HasPrefix(strings.TrimSpace(host), subdomainPrefix)
}

// ValidateAllowHost checks the syntax of one @allow_host value: "*", a
// bare hostname, or "*." followed by a hostname of at least two labels, so
// a wildcard can never cover a whole top-level domain.
func ValidateAllowHost(host string) error {
	if host == "*" {
		return nil
	}
	name := strings.TrimPrefix(host, subdomainPrefix)
	if name == "" || strings.ContainsAny(name, "/ :*") {
		return fmt.Errorf("invalid @allow_host %q: must be a bare hostname, \"*.\" and a hostname, or \"*\"", host)
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if label == "" {
			return fmt.Errorf("invalid @allow_host %q: empty label", host)
		}
	}
	if IsSubdomainWildcard(host) && len(labels) < 2 {
		return fmt.Errorf("invalid @allow_host %q: a wildcard needs a domain of at least two labels", host)
	}
	return nil
}

// allows reports whether a lowercase hostname is listed.
func (list HostAllowList) allows(host string) bool {
	if list.wildcard || list.hosts[host] {
		return true
	}
	for _, suffix := range list.suffixes {
		if len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// Check reports whether host may be dialed. IP literals pass only when
// public and only under "*"; hostnames must be listed (or "*" set).
// Dial-time resolution through ResolvePublic still refuses local zones and
// non-public answers.
func (list HostAllowList) Check(host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if splitHost, _, err := net.SplitHostPort(host); err == nil {
		host = splitHost
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrBlockedAddress)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !IsPublicIP(ip) {
			return fmt.Errorf("dial to %q blocked: %w", host, ErrBlockedAddress)
		}
		if !list.wildcard {
			return fmt.Errorf("host %q is not in plugin allow-list: %w", host, ErrHostNotAllowed)
		}
		return nil
	}
	if !list.allows(host) {
		return fmt.Errorf("host %q is not in plugin allow-list: %w", host, ErrHostNotAllowed)
	}
	return nil
}

// ErrHostNotAllowed reports a hostname outside the plugin allow-list.
var ErrHostNotAllowed = errors.New("host is not allowed")

// Resolver is the DNS surface ResolvePublic needs; net.DefaultResolver
// satisfies it.
type Resolver interface {
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
}

// ResolvePublic resolves host and returns the first public address. IP
// literals are checked directly. ipv4Only restricts both literals and
// answers to IPv4. Callers dial the returned IP, never the name again, which
// closes DNS rebinding between check and dial.
func ResolvePublic(ctx context.Context, resolver Resolver, host string, ipv4Only bool) (net.IP, error) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return nil, fmt.Errorf("%w: empty host", ErrBlockedAddress)
	}
	if ip := net.ParseIP(host); ip != nil {
		if ipv4Only {
			if ip = ip.To4(); ip == nil {
				return nil, fmt.Errorf("%w: IPv6 address %q is not allowed", ErrBlockedAddress, host)
			}
		}
		if !IsPublicIP(ip) {
			return nil, fmt.Errorf("%w: %q", ErrBlockedAddress, host)
		}
		return ip, nil
	}
	if IsLocalHostname(host) {
		return nil, fmt.Errorf("%w: local hostname %q", ErrBlockedAddress, host)
	}
	network := "ip"
	if ipv4Only {
		network = "ip4"
	}
	ips, err := resolver.LookupIP(ctx, network, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", host, err)
	}
	for _, candidate := range ips {
		if ipv4Only {
			candidate = candidate.To4()
		}
		if candidate != nil && IsPublicIP(candidate) {
			return candidate, nil
		}
	}
	return nil, fmt.Errorf("%w: every address of %q is non-public", ErrBlockedAddress, host)
}

// DialContext returns a dial function that resolves the target through
// ResolvePublic and dials the pinned address.
func DialContext(dialer *net.Dialer, resolver Resolver) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ip, err := ResolvePublic(ctx, resolver, host, false)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
}

// DialContextWithIPv6 returns a dial function that resolves the target through
// ResolvePublic under setting and dials the pinned address.
func DialContextWithIPv6(dialer *net.Dialer, resolver Resolver, setting IPv6Setting) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, _ string, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		dialNetwork, ipv4Only, err := setting.Network(ctx)
		if err != nil {
			return nil, err
		}
		ip, err := ResolvePublic(ctx, resolver, host, ipv4Only)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, dialNetwork, net.JoinHostPort(ip.String(), port))
	}
}

// CheckURL validates scheme and host of one URL without DNS. Dial-time
// resolution still applies through the guarded transport.
func CheckURL(target *url.URL) error {
	if target == nil {
		return fmt.Errorf("%w: empty url", ErrBlockedAddress)
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return fmt.Errorf("scheme %q not allowed: only http/https", target.Scheme)
	}
	if _, public := PublicHostLiteral(target.Hostname()); !public {
		return fmt.Errorf("%w: %q", ErrBlockedAddress, target.Hostname())
	}
	return nil
}
