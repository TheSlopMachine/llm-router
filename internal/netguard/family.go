package netguard

import "context"

// IPv6Setting reports whether direct connections to providers may use IPv6.
// Every new connection asks again, so a change applies without a restart. A
// nil setting keeps them on IPv4.
type IPv6Setting func(ctx context.Context) (bool, error)

// Network returns the dial network of a new direct connection and whether
// ResolvePublic must keep to IPv4.
func (setting IPv6Setting) Network(ctx context.Context) (network string, ipv4Only bool, err error) {
	if setting == nil {
		return "tcp4", true, nil
	}
	allowed, err := setting(ctx)
	if err != nil {
		return "", true, err
	}
	if allowed {
		return "tcp", false, nil
	}
	return "tcp4", true, nil
}
