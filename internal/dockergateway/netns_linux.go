//go:build linux

package dockergateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

const (
	netnsBypassMark = 0x1
	soOriginalDst   = 80 // linux/netfilter_ipv4.h SO_ORIGINAL_DST
)

// NetnsConfig configures the transparent netns sidecar.
type NetnsConfig struct {
	GatewayAddr string
	Token       string
	RouteKey    string
	AllowHosts  []string
}

// ProbeNFTables verifies that the container kernel supports nf_tables nat
// redirect rules.
func ProbeNFTables() error {
	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("open nftables netlink: %w", err)
	}
	table := conn.AddTable(&nftables.Table{
		Family: nftables.TableFamilyIPv4,
		Name:   "llmr_probe",
	})
	chain := conn.AddChain(&nftables.Chain{
		Name:     "output",
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityNATDest,
	})
	conn.AddRule(&nftables.Rule{
		Table: table,
		Chain: chain,
		Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryUint32(netnsBypassMark)},
			&expr.Verdict{Kind: expr.VerdictAccept},
		},
	})
	if err := conn.Flush(); err != nil {
		return fmt.Errorf("probe nftables flush: %w", err)
	}
	conn.DelTable(table)
	_ = conn.Flush()
	return nil
}

// RunNetns installs transparent nftables capture rules, Fake-IP DNS,
// SO_ORIGINAL_DST TCP redirector, and local unauthenticated proxy listener.
func RunNetns(ctx context.Context, cfg NetnsConfig) error {
	internalCIDRs, err := discoverInternalCIDRs()
	if err != nil {
		return err
	}
	if err := installNetnsNFTables(internalCIDRs); err != nil {
		return err
	}

	pool := NewFakeIPPool()
	dns := NewDNSServer(cfg.AllowHosts, pool, "127.0.0.11:53", dialMarked, func(host, reason string) {
		_ = WriteFrame(os.Stdout, Event{Event: EventEgressBlocked, Host: host, Reason: reason})
	})

	errCh := make(chan error, 4)
	go func() { errCh <- dns.ServeUDP(ctx, DefaultNetnsDNSListen) }()
	go func() { errCh <- dns.ServeTCP(ctx, DefaultNetnsDNSListen) }()
	go func() { errCh <- serveTransparentTCP(ctx, DefaultNetnsTransListen, cfg, pool) }()
	go func() { errCh <- serveNetnsLocalProxy(ctx, DefaultNetnsProxyListen, cfg) }()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

func dialMarked(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := net.Dialer{
		Timeout: dialTimeout,
		Control: func(_, _ string, rawConn syscall.RawConn) error {
			var sockErr error
			if err := rawConn.Control(func(fd uintptr) {
				sockErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, netnsBypassMark)
			}); err != nil {
				return err
			}
			return sockErr
		},
	}
	return dialer.DialContext(ctx, network, addr)
}

func discoverInternalCIDRs() ([]netip.Prefix, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	var prefixes []netip.Prefix
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip4 := ipNet.IP.To4(); ip4 != nil {
				ones, _ := ipNet.Mask.Size()
				if addr, ok := netip.AddrFromSlice(ip4); ok {
					prefixes = append(prefixes, netip.PrefixFrom(addr, ones).Masked())
				}
			}
		}
	}
	return prefixes, nil
}

func installNetnsNFTables(internalCIDRs []netip.Prefix) error {
	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("open nftables: %w", err)
	}
	// Clean any previous table on restart.
	conn.DelTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "llmr_netns"})
	conn.DelTable(&nftables.Table{Family: nftables.TableFamilyIPv6, Name: "llmr_netns6"})
	_ = conn.Flush()

	t4 := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "llmr_netns"})
	natOut := conn.AddChain(&nftables.Chain{
		Name:     "output_nat",
		Table:    t4,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityNATDest,
	})
	filterOut := conn.AddChain(&nftables.Chain{
		Name:     "output_filter",
		Table:    t4,
		Type:     nftables.ChainTypeFilter,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityFilter,
	})

	acceptMark := []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryUint32(netnsBypassMark)},
		&expr.Verdict{Kind: expr.VerdictAccept},
	}
	conn.AddRule(&nftables.Rule{Table: t4, Chain: natOut, Exprs: acceptMark})
	conn.AddRule(&nftables.Rule{Table: t4, Chain: filterOut, Exprs: acceptMark})

	// Redirect UDP/53 and TCP/53 to :5353 before loopback accept so Docker's
	// embedded DNS (127.0.0.11:53) hits Fake-IP DNS; dialMarked bypasses via SO_MARK.
	conn.AddRule(&nftables.Rule{Table: t4, Chain: natOut, Exprs: redirectPort(unix.IPPROTO_UDP, 53, 5353)})
	conn.AddRule(&nftables.Rule{Table: t4, Chain: natOut, Exprs: redirectPort(unix.IPPROTO_TCP, 53, 5353)})

	// Accept loopback 127.0.0.0/8.
	loopbackPrefix := netip.MustParsePrefix("127.0.0.0/8")
	conn.AddRule(&nftables.Rule{Table: t4, Chain: natOut, Exprs: daddrAccept(loopbackPrefix)})
	conn.AddRule(&nftables.Rule{Table: t4, Chain: filterOut, Exprs: daddrAccept(loopbackPrefix)})

	// Accept internal Docker subnet(s) so peer containers & open_http work.
	for _, cidr := range internalCIDRs {
		conn.AddRule(&nftables.Rule{Table: t4, Chain: natOut, Exprs: daddrAccept(cidr)})
		conn.AddRule(&nftables.Rule{Table: t4, Chain: filterOut, Exprs: daddrAccept(cidr)})
	}

	// Redirect all remaining outbound TCP to :15001.
	conn.AddRule(&nftables.Rule{
		Table: t4,
		Chain: natOut,
		Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
			&expr.Immediate{Register: 1, Data: binaryPort(15001)},
			&expr.Redir{RegisterProtoMin: 1},
		},
	})

	// Reject remaining outbound UDP (e.g. QUIC/HTTP3) for instant TCP fallback.
	conn.AddRule(&nftables.Rule{
		Table: t4,
		Chain: filterOut,
		Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_UDP}},
			&expr.Reject{Type: unix.NFT_REJECT_ICMP_UNREACH, Code: 3}, // ICMP port-unreachable
		},
	})

	// Drop non-loopback IPv6 outbound so dual-stack apps never bypass IPv4 rules.
	t6 := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv6, Name: "llmr_netns6"})
	filter6 := conn.AddChain(&nftables.Chain{
		Name:     "output_filter",
		Table:    t6,
		Type:     nftables.ChainTypeFilter,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityFilter,
	})
	lo6 := netip.MustParseAddr("::1").As16()
	conn.AddRule(&nftables.Rule{
		Table: t6,
		Chain: filter6,
		Exprs: []expr.Any{
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 24, Len: 16},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: lo6[:]},
			&expr.Verdict{Kind: expr.VerdictAccept},
		},
	})
	conn.AddRule(&nftables.Rule{
		Table: t6,
		Chain: filter6,
		Exprs: []expr.Any{&expr.Verdict{Kind: expr.VerdictDrop}},
	})

	if err := conn.Flush(); err != nil {
		return fmt.Errorf("flush netns nftables: %w", err)
	}
	return nil
}

func daddrAccept(prefix netip.Prefix) []expr.Any {
	ip4 := prefix.Addr().As4()
	mask := net.CIDRMask(prefix.Bits(), 32)
	return []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask, Xor: []byte{0, 0, 0, 0}},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ip4[:]},
		&expr.Verdict{Kind: expr.VerdictAccept},
	}
}

func redirectPort(proto byte, dport, toPort uint16) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryPort(dport)},
		&expr.Immediate{Register: 1, Data: binaryPort(toPort)},
		&expr.Redir{RegisterProtoMin: 1},
	}
}

func binaryUint32(v uint32) []byte {
	b := make([]byte, 4)
	binary.NativeEndian.PutUint32(b, v)
	return b
}

func binaryPort(port uint16) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, port)
	return b
}

func originalDst(conn net.Conn) (netip.Addr, int, error) {
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return netip.Addr{}, 0, errors.New("not a tcp connection")
	}
	raw, err := tcpConn.SyscallConn()
	if err != nil {
		return netip.Addr{}, 0, err
	}
	var mreq *unix.IPv6Mreq
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		mreq, sockErr = unix.GetsockoptIPv6Mreq(int(fd), unix.SOL_IP, soOriginalDst)
	}); err != nil {
		return netip.Addr{}, 0, err
	}
	if sockErr != nil {
		return netip.Addr{}, 0, sockErr
	}
	// struct sockaddr_in: [0..1]=family, [2..3]=port (big endian), [4..7]=sin_addr
	port := int(binary.BigEndian.Uint16(mreq.Multiaddr[2:4]))
	ip := netip.AddrFrom4([4]byte{mreq.Multiaddr[4], mreq.Multiaddr[5], mreq.Multiaddr[6], mreq.Multiaddr[7]})
	return ip, port, nil
}

func serveTransparentTCP(ctx context.Context, addr string, cfg NetnsConfig, pool *FakeIPPool) error {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go handleTransparentConn(ctx, c, cfg, pool)
	}
}

func handleTransparentConn(ctx context.Context, conn net.Conn, cfg NetnsConfig, pool *FakeIPPool) {
	defer conn.Close()
	origIP, port, err := originalDst(conn)
	if err != nil {
		return
	}
	host := origIP.String()
	if mapped, ok := pool.Lookup(origIP); ok {
		host = mapped
	}
	upstream, err := dialGatewayTunnel(ctx, cfg, host, port)
	if err != nil {
		return
	}
	defer upstream.Close()
	Pipe(conn, upstream)
}

func dialGatewayTunnel(ctx context.Context, cfg NetnsConfig, host string, port int) (net.Conn, error) {
	upstream, err := dialMarked(ctx, "tcp", cfg.GatewayAddr)
	if err != nil {
		return nil, err
	}
	_ = upstream.SetDeadline(time.Now().Add(dialTimeout))
	err = WriteFrame(upstream, StreamHeader{
		Kind:     StreamKindTCP,
		RouteKey: cfg.RouteKey,
		Host:     host,
		Port:     port,
		Token:    cfg.Token,
	})
	if err != nil {
		upstream.Close()
		return nil, err
	}
	reader := bufio.NewReader(upstream)
	var reply DialReply
	if err := ReadFrame(reader, &reply); err != nil {
		upstream.Close()
		return nil, err
	}
	if !reply.OK {
		upstream.Close()
		return nil, errors.New(reply.Error)
	}
	_ = upstream.SetDeadline(time.Time{})
	if reader.Buffered() > 0 {
		return &bufferedGatewayConn{Conn: upstream, reader: reader}, nil
	}
	return upstream, nil
}

type bufferedGatewayConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedGatewayConn) Read(p []byte) (int, error) {
	if c.reader != nil {
		if c.reader.Buffered() > 0 {
			return c.reader.Read(p)
		}
		c.reader = nil
	}
	return c.Conn.Read(p)
}

func serveNetnsLocalProxy(ctx context.Context, addr string, cfg NetnsConfig) error {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go handleNetnsLocalProxyConn(ctx, c, cfg)
	}
}

func handleNetnsLocalProxyConn(ctx context.Context, conn net.Conn, cfg NetnsConfig) {
	defer conn.Close()
	// A client that never finishes its handshake would hold the goroutine
	// forever. Each handshake path clears the deadline before piping.
	_ = conn.SetReadDeadline(time.Now().Add(readHeaderTimeout))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x05 {
		handleNetnsSOCKS5(ctx, conn, reader, cfg)
		return
	}
	method, target, headers, err := readRequestHeaders(reader)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if method == "CONNECT" {
		host, portStr, err := net.SplitHostPort(target)
		if err != nil {
			writeErrorResponse(conn, 400, "Bad Request", "CONNECT target must be host:port", nil)
			return
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			writeErrorResponse(conn, 400, "Bad Request", "invalid port", nil)
			return
		}
		upstream, err := dialGatewayTunnel(ctx, cfg, host, port)
		if err != nil {
			writeErrorResponse(conn, 502, "Bad Gateway", err.Error(), nil)
			return
		}
		defer upstream.Close()
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if buffered := reader.Buffered(); buffered > 0 {
			pending := make([]byte, buffered)
			if _, err := io.ReadFull(reader, pending); err != nil {
				return
			}
			if _, err := upstream.Write(pending); err != nil {
				return
			}
		}
		Pipe(conn, upstream)
		return
	}
	proxy := &Proxy{
		dial: func(dialCtx context.Context, _ string, address string) (net.Conn, error) {
			host, portStr, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			port, err := strconv.Atoi(portStr)
			if err != nil {
				return nil, err
			}
			return dialGatewayTunnel(dialCtx, cfg, host, port)
		},
	}
	proxy.serveHTTP(ctx, conn, reader, method, target, headers)
}

func handleNetnsSOCKS5(ctx context.Context, conn net.Conn, reader *bufio.Reader, cfg NetnsConfig) {
	var hdr [2]byte
	if _, err := io.ReadFull(reader, hdr[:]); err != nil {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	var reqHdr [4]byte
	if _, err := io.ReadFull(reader, reqHdr[:]); err != nil {
		return
	}
	if reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
		_, _ = conn.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var host string
	switch reqHdr[3] {
	case 0x01:
		var ip [4]byte
		if _, err := io.ReadFull(reader, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	case 0x04:
		var ip [16]byte
		if _, err := io.ReadFull(reader, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	case 0x03:
		ln, err := reader.ReadByte()
		if err != nil {
			return
		}
		domain := make([]byte, int(ln))
		if _, err := io.ReadFull(reader, domain); err != nil {
			return
		}
		host = strings.TrimSpace(string(domain))
	default:
		_, _ = conn.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(reader, portBuf[:]); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	port := int(binary.BigEndian.Uint16(portBuf[:]))
	upstream, err := dialGatewayTunnel(ctx, cfg, host, port)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x04, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	if buffered := reader.Buffered(); buffered > 0 {
		pending := make([]byte, buffered)
		if _, err := io.ReadFull(reader, pending); err != nil {
			return
		}
		if _, err := upstream.Write(pending); err != nil {
			return
		}
	}
	Pipe(conn, upstream)
}
