package generic

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

func TestDirectTransportFollowsTheNetworkSetting(t *testing.T) {
	overIPv4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on IPv4 loopback: %v", err)
	}
	defer overIPv4.Close()
	overIPv6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	defer overIPv6.Close()

	allowed := false
	var failure error
	transport := newDirectTransport(func(context.Context) (bool, error) { return allowed, failure })
	defer transport.CloseIdleConnections()
	dial := func(transportSetting netguard.IPv6Setting, address string) error {
		connection, err := newDirectTransport(transportSetting).DialContext(context.Background(), "tcp6", address)
		if err == nil {
			connection.Close()
		}
		return err
	}
	// Without a setting the transport overrides the network of the caller.
	if err := dial(nil, overIPv4.Addr().String()); err != nil {
		t.Fatalf("IPv4 by default: %v", err)
	}
	if err := dial(nil, overIPv6.Addr().String()); err == nil {
		t.Fatal("the default reaches an IPv6 address")
	}
	// A change applies to the next connection of the same transport.
	if _, err := transport.DialContext(context.Background(), "tcp", overIPv6.Addr().String()); err == nil {
		t.Fatal("IPv6 is off and reaches an IPv6 address")
	}
	allowed = true
	connection, err := transport.DialContext(context.Background(), "tcp", overIPv6.Addr().String())
	if err != nil {
		t.Fatalf("IPv6 is on: %v", err)
	}
	connection.Close()
	failure = errors.New("settings not readable")
	if _, err := transport.DialContext(context.Background(), "tcp", overIPv4.Addr().String()); !errors.Is(err, failure) {
		t.Fatalf("unreadable setting: %v", err)
	}
}
