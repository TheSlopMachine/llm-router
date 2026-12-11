package dockergateway

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Additional environment variables and defaults for the gateway uplink and
// netns sidecar.
const (
	EnvironmentGatewayAddr = "LLMR_GATEWAY_ADDR"
	EnvironmentRouteKey    = "LLMR_ROUTE_KEY"

	DefaultTunnelListen     = ":3129"
	DefaultUplinkSocket     = "/tmp/llmr-uplink.sock"
	DefaultNetnsProxyListen = "127.0.0.1:3128"
	DefaultNetnsTransListen = "127.0.0.1:15001"
	DefaultNetnsDNSListen   = "127.0.0.1:5353"

	RouteModeDirect = "direct"
	RouteModeProxy  = "proxy"
)

// Stream kinds carried over the yamux uplink and internal tunnel.
const (
	StreamKindControl = "control"
	StreamKindTCP     = "tcp"
	StreamKindHTTP    = "http"
	StreamKindRelay   = "relay"
)

// Control message types between router and gateway.
const (
	ControlTypePolicy        = "policy"
	ControlTypeEgressBlocked = "egress_blocked"
)

const maxFrameBytes = 64 << 10

// StreamHeader is the first JSON line written on every yamux stream and
// internal netns->gateway tunnel connection.
type StreamHeader struct {
	Kind     string `json:"kind"`
	RouteKey string `json:"route_key,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Target   string `json:"target,omitempty"`
	Token    string `json:"token,omitempty"`
}

// ControlMessage travels on the long-lived control stream.
type ControlMessage struct {
	Type         string            `json:"type"`
	AllowHosts   []string          `json:"allow_hosts,omitempty"`
	Routes       map[string]string `json:"routes,omitempty"`
	DefaultRoute string            `json:"default_route,omitempty"`
	Host         string            `json:"host,omitempty"`
	Reason       string            `json:"reason,omitempty"`
}

// DialReply is returned by the receiver of a tcp or relay stream before
// raw byte piping begins.
type DialReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// WriteFrame writes one JSON object terminated by '\n'.
func WriteFrame(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

// ReadFrame reads one newline-delimited JSON object into dst.
func ReadFrame(r *bufio.Reader, dst any) error {
	line, err := r.ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return io.EOF
		}
		if len(line) == 0 {
			return err
		}
	}
	if len(line) > maxFrameBytes {
		return fmt.Errorf("frame exceeds %d bytes", maxFrameBytes)
	}
	return json.Unmarshal(line, dst)
}
