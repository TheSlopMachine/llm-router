// Package network implements router networks: routers that share provider
// capacity with each other. It owns node identities, the signed roster,
// invites, peer links, membership sync, offers, request balancing and the
// shares this router gives. docs/BACKEND.md describes the parts.
package network

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// Identity is the key of this router in one network. The node id derives
// from the public key, so a node id can never be claimed with another key.
type Identity struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	NodeID  string
}

var nodeIDEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NodeIDFor returns the node id of a public key: base32 of the first 16
// bytes of its SHA-256, 26 lowercase characters.
func NodeIDFor(public ed25519.PublicKey) string {
	sum := sha256.Sum256(public)
	return strings.ToLower(nodeIDEncoding.EncodeToString(sum[:16]))
}

// newIdentity generates a fresh node key.
func newIdentity() (Identity, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, fmt.Errorf("generate node key: %w", err)
	}
	return Identity{Private: private, Public: public, NodeID: NodeIDFor(public)}, nil
}

// identityFromSeed restores a node key from its stored seed.
func identityFromSeed(seed []byte) (Identity, error) {
	if len(seed) != ed25519.SeedSize {
		return Identity{}, fmt.Errorf("node key seed holds %d bytes, want %d", len(seed), ed25519.SeedSize)
	}
	private := ed25519.NewKeyFromSeed(seed)
	public, ok := private.Public().(ed25519.PublicKey)
	if !ok {
		return Identity{}, errors.New("node key has no ed25519 public key")
	}
	return Identity{Private: private, Public: public, NodeID: NodeIDFor(public)}, nil
}

// certificate returns a self-signed TLS certificate for the node key. Peers
// trust the key, never the certificate chain.
func (identity Identity) certificate() (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate certificate serial: %w", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: identity.NodeID},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(100, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, identity.Public, identity.Private)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("create node certificate: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: identity.Private}, nil
}

// tlsConfig builds a mutual TLS 1.3 configuration around the node key.
// verify receives the peer's Ed25519 key; the certificate chain is ignored.
func tlsConfig(identity Identity, verify func(ed25519.PublicKey) error) (*tls.Config, error) {
	certificate, err := identity.certificate()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAnyClientCert,
		// Peers authenticate by key, not by a certificate authority. The
		// key check happens in VerifyPeerCertificate on both sides.
		InsecureSkipVerify: true,
		ServerName:         "llm-router",
		VerifyPeerCertificate: func(rawCertificates [][]byte, _ [][]*x509.Certificate) error {
			public, err := certificateKey(rawCertificates)
			if err != nil {
				return err
			}
			return verify(public)
		},
	}, nil
}

// certificateKey extracts the Ed25519 key of the first peer certificate.
func certificateKey(rawCertificates [][]byte) (ed25519.PublicKey, error) {
	if len(rawCertificates) == 0 {
		return nil, errors.New("peer presents no certificate")
	}
	parsed, err := x509.ParseCertificate(rawCertificates[0])
	if err != nil {
		return nil, fmt.Errorf("parse peer certificate: %w", err)
	}
	public, ok := parsed.PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("peer certificate key is not ed25519")
	}
	return public, nil
}

// peerKey returns the verified Ed25519 key of a finished TLS session.
func peerKey(state tls.ConnectionState) (ed25519.PublicKey, error) {
	if len(state.PeerCertificates) == 0 {
		return nil, errors.New("peer presents no certificate")
	}
	public, ok := state.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("peer certificate key is not ed25519")
	}
	return public, nil
}
