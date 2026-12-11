//go:build !linux

package dockergateway

import (
	"context"
	"errors"
)

// NetnsConfig configures the transparent netns sidecar.
type NetnsConfig struct {
	GatewayAddr string
	Token       string
	RouteKey    string
	AllowHosts  []string
}

// ProbeNFTables reports that netns nftables capture requires Linux.
func ProbeNFTables() error {
	return errors.New("nftables probe requires linux")
}

// RunNetns reports that netns requires Linux.
func RunNetns(context.Context, NetnsConfig) error {
	return errors.New("netns requires linux")
}
