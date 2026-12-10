// Package httpclient builds HTTP clients pinned to public addresses via netguard.
package httpclient

import (
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

// maxRedirects bounds redirect chains on guarded clients.
const maxRedirects = 10

// New returns an HTTP client that only reaches public http(s) destinations:
// every dial pins a validated public address, every redirect hop re-checks
// scheme and host, and environment proxies are ignored.
func New(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           netguard.DialContext(dialer, net.DefaultResolver),
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			return netguard.CheckURL(request.URL)
		},
	}
}
