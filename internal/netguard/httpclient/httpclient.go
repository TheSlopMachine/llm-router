// Package httpclient builds HTTP clients pinned to public addresses via netguard.
package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

// maxRedirects bounds redirect chains on guarded clients.
const maxRedirects = 10

func guardedRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("too many redirects")
	}
	return netguard.CheckURL(request.URL)
}

func newTransport(timeout time.Duration, dial func(ctx context.Context, network, address string) (net.Conn, error)) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
}

// New returns an HTTP client that only reaches public http(s) destinations:
// every dial pins a validated public address, every redirect hop re-checks
// scheme and host, and environment proxies are ignored.
func New(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	return &http.Client{
		Timeout:       timeout,
		Transport:     newTransport(timeout, netguard.DialContext(dialer, net.DefaultResolver)),
		CheckRedirect: guardedRedirect,
	}
}

// NewWithIPv6 returns a guarded HTTP client that obeys setting for IPv4 vs IPv6.
func NewWithIPv6(timeout time.Duration, setting netguard.IPv6Setting) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	return &http.Client{
		Timeout:       timeout,
		Transport:     newTransport(timeout, netguard.DialContextWithIPv6(dialer, net.DefaultResolver, setting)),
		CheckRedirect: guardedRedirect,
	}
}

// NewStreamingWithIPv6 returns a guarded HTTP client without a fixed total
// request timeout so large bodies (such as Git pack transfers) can stream
// under the caller's context deadline while dial, TLS and header waits stay bounded.
func NewStreamingWithIPv6(headerTimeout time.Duration, setting netguard.IPv6Setting) *http.Client {
	dialer := &net.Dialer{Timeout: headerTimeout}
	return &http.Client{
		Transport:     newTransport(headerTimeout, netguard.DialContextWithIPv6(dialer, net.DefaultResolver, setting)),
		CheckRedirect: guardedRedirect,
	}
}
