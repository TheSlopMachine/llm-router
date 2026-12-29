package dockergateway

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/netguard"
)

const maxFakeIPEntries = 16384

// FakeIPPool maps external hostnames to synthetic IPv4 addresses in
// 198.18.0.0/15 (RFC 2544, reserved in netguard) and back.
type FakeIPPool struct {
	mu      sync.Mutex
	byHost  map[string]netip.Addr
	byIP    map[netip.Addr]string
	ring    []string
	nextIdx uint32
}

// NewFakeIPPool initializes a FakeIPPool.
func NewFakeIPPool() *FakeIPPool {
	return &FakeIPPool{
		byHost:  make(map[string]netip.Addr),
		byIP:    make(map[netip.Addr]string),
		nextIdx: 10, // start at 198.18.0.10
	}
}

// Assign returns the Fake-IP for host, allocating one if absent.
func (p *FakeIPPool) Assign(host string) netip.Addr {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	p.mu.Lock()
	defer p.mu.Unlock()
	if ip, ok := p.byHost[host]; ok {
		return ip
	}
	if len(p.ring) >= maxFakeIPEntries {
		evictHost := p.ring[0]
		p.ring = p.ring[1:]
		if oldIP, ok := p.byHost[evictHost]; ok {
			delete(p.byIP, oldIP)
			delete(p.byHost, evictHost)
		}
	}
	offset := p.nextIdx
	p.nextIdx++
	if p.nextIdx >= 131000 {
		p.nextIdx = 10
	}
	ip := netip.AddrFrom4([4]byte{198, 18 + byte(offset>>16), byte(offset >> 8), byte(offset)})
	if prevHost, used := p.byIP[ip]; used {
		delete(p.byHost, prevHost)
	}
	p.byHost[host] = ip
	p.byIP[ip] = host
	p.ring = append(p.ring, host)
	return ip
}

// Lookup returns the hostname assigned to ip, if any.
func (p *FakeIPPool) Lookup(ip netip.Addr) (string, bool) {
	ip = ip.Unmap()
	p.mu.Lock()
	defer p.mu.Unlock()
	host, ok := p.byIP[ip]
	return host, ok
}

// DNSServer answers DNS queries inside the netns sidecar. External allowed
// FQDNs receive Fake-IPs; blocked FQDNs receive REFUSED; internal/single-label
// names forward to Docker's embedded DNS (127.0.0.11:53).
type DNSServer struct {
	allowList   netguard.HostAllowList
	pool        *FakeIPPool
	upstreamDNS string
	dialMarked  func(ctx context.Context, network, addr string) (net.Conn, error)
	onBlocked   func(host, reason string)
}

// NewDNSServer builds a DNSServer.
func NewDNSServer(allowHosts []string, pool *FakeIPPool, upstreamDNS string, dialMarked func(context.Context, string, string) (net.Conn, error), onBlocked func(string, string)) *DNSServer {
	if upstreamDNS == "" {
		upstreamDNS = "127.0.0.11:53"
	}
	return &DNSServer{
		allowList:   netguard.NewHostAllowList(allowHosts),
		pool:        pool,
		upstreamDNS: upstreamDNS,
		dialMarked:  dialMarked,
		onBlocked:   onBlocked,
	}
}

// ServeUDP runs the UDP DNS listener until ctx ends.
func (s *DNSServer) ServeUDP(ctx context.Context, addr string) error {
	pc, err := net.ListenPacket("udp4", addr)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()
	buf := make([]byte, 4096)
	for {
		n, remote, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		pkt := append([]byte(nil), buf[:n]...)
		go func() {
			resp := s.handleQuery(ctx, pkt)
			if len(resp) > 0 {
				_, _ = pc.WriteTo(resp, remote)
			}
		}()
	}
}

// ServeTCP runs the TCP DNS listener until ctx ends.
func (s *DNSServer) ServeTCP(ctx context.Context, addr string) error {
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
		go s.serveTCPQuery(ctx, c)
	}
}

// serveTCPQuery answers one length-prefixed query and closes the
// connection.
func (s *DNSServer) serveTCPQuery(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	// A client that never sends its query would hold the goroutine forever.
	_ = conn.SetReadDeadline(time.Now().Add(readHeaderTimeout))
	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return
	}
	qlen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if qlen <= 0 || qlen > 4096 {
		return
	}
	pkt := make([]byte, qlen)
	if _, err := io.ReadFull(conn, pkt); err != nil {
		return
	}
	resp := s.handleQuery(ctx, pkt)
	if len(resp) == 0 {
		return
	}
	var outLen [2]byte
	binary.BigEndian.PutUint16(outLen[:], uint16(len(resp)))
	_, _ = conn.Write(append(outLen[:], resp...))
}

func (s *DNSServer) handleQuery(ctx context.Context, pkt []byte) []byte {
	name, qtype, qend, ok := parseDNSQuestion(pkt)
	if !ok {
		return nil
	}
	lower := strings.ToLower(strings.TrimSuffix(name, "."))
	// Refuse host-local names before forwarding or issuing a Fake-IP; keep
	// .internal and .local on Docker DNS for internal container discovery.
	if netguard.IsLocalHostname(lower) && !strings.HasSuffix(lower, ".internal") && !strings.HasSuffix(lower, ".local") {
		if s.onBlocked != nil {
			s.onBlocked(lower, "not_public")
		}
		return buildDNSResponse(pkt, qend, 5, nil) // REFUSED
	}
	if lower == "" || !strings.Contains(lower, ".") || strings.HasSuffix(lower, ".internal") || strings.HasSuffix(lower, ".local") {
		if resp, err := s.forwardUpstream(ctx, pkt); err == nil {
			return resp
		}
		return buildDNSResponse(pkt, qend, 2, nil) // SERVFAIL
	}
	if err := s.allowList.Check(lower); err != nil {
		if s.onBlocked != nil {
			s.onBlocked(lower, blockReason(err))
		}
		return buildDNSResponse(pkt, qend, 5, nil) // REFUSED
	}
	switch qtype {
	case 1: // A
		ip := s.pool.Assign(lower)
		ip4 := ip.As4()
		return buildDNSResponse(pkt, qend, 0, ip4[:])
	case 28: // AAAA -> empty NOERROR so client uses IPv4 Fake-IP
		return buildDNSResponse(pkt, qend, 0, nil)
	default:
		return buildDNSResponse(pkt, qend, 0, nil)
	}
}

func (s *DNSServer) forwardUpstream(ctx context.Context, pkt []byte) ([]byte, error) {
	if s.dialMarked == nil {
		return nil, errors.New("no upstream dns dialer")
	}
	fctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := s.dialMarked(fctx, "udp", s.upstreamDNS)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(pkt); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func parseDNSQuestion(pkt []byte) (name string, qtype uint16, qend int, ok bool) {
	if len(pkt) < 12 {
		return "", 0, 0, false
	}
	qdcount := binary.BigEndian.Uint16(pkt[4:6])
	if qdcount == 0 {
		return "", 0, 0, false
	}
	pos := 12
	var labels []string
	for {
		if pos >= len(pkt) {
			return "", 0, 0, false
		}
		ln := int(pkt[pos])
		pos++
		if ln == 0 {
			break
		}
		if ln > 63 || pos+ln > len(pkt) {
			return "", 0, 0, false
		}
		labels = append(labels, string(pkt[pos:pos+ln]))
		pos += ln
	}
	if pos+4 > len(pkt) {
		return "", 0, 0, false
	}
	qtype = binary.BigEndian.Uint16(pkt[pos : pos+2])
	return strings.Join(labels, "."), qtype, pos + 4, true
}

func buildDNSResponse(query []byte, qend int, rcode byte, aRecord []byte) []byte {
	if qend > len(query) || len(query) < 12 {
		return nil
	}
	resp := make([]byte, qend)
	copy(resp, query[:qend])
	// QR=1, keep RD bit, set RA=1, set RCODE
	resp[2] = 0x80 | (query[2] & 0x01)
	resp[3] = 0x80 | (rcode & 0x0F)
	binary.BigEndian.PutUint16(resp[4:6], 1)  // QDCOUNT
	binary.BigEndian.PutUint16(resp[8:10], 0) // NSCOUNT
	binary.BigEndian.PutUint16(resp[10:12], 0)
	if len(aRecord) == 4 && rcode == 0 {
		binary.BigEndian.PutUint16(resp[6:8], 1) // ANCOUNT
		// Name pointer to offset 12 (0xC00C), Type A (1), Class IN (1), TTL 30s, RDLENGTH 4
		resp = append(resp, 0xC0, 0x0C, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x1E, 0x00, 0x04)
		resp = append(resp, aRecord...)
	} else {
		binary.BigEndian.PutUint16(resp[6:8], 0)
	}
	return resp
}
