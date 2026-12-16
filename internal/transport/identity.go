package transport

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Pinned identities (H2): each node generates its own key pair locally and a
// self-signed certificate carrying only public material. No certificate
// authority is involved and no private key ever leaves the node. Trust is
// established by exchanging the public key id (SHA-256 of the
// SubjectPublicKeyInfo) and pinning it:
//
//   - a server accepts a client only if the client's key id equals the key id
//     registered for that node id in the server's nervous node registry (the
//     same check CA mode already performs after chain verification);
//   - a client accepts a server only if the server's key id equals the key id
//     the client pinned for that peer.

// ErrPinnedKeyRequired is returned when a client has neither a CA nor a
// pinned peer key id, which would leave the server unauthenticated.
var ErrPinnedKeyRequired = errors.New("transport: a CA certificate or a pinned peer key id is required")

// GenerateIdentity creates a node-local P-256 key and a self-signed
// certificate for nodeID in dir as <nodeID>.crt and <nodeID>.key (0600). It
// refuses to overwrite an existing key so a node identity is never silently
// replaced.
func GenerateIdentity(dir, nodeID string, ttl time.Duration) (*x509.Certificate, error) {
	if nodeID == "" {
		return nil, fmt.Errorf("transport: node id is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	certPath := filepath.Join(dir, nodeID+".crt")
	keyPath := filepath.Join(dir, nodeID+".key")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: nodeID},
		DNSNames:              []string{nodeID},
		NotBefore:             time.Now().Add(-5 * time.Minute),
		NotAfter:              time.Now().Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	keyFile, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("transport: refusing to replace node key: %w", err)
	}
	if err := pem.Encode(keyFile, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}); err != nil {
		_ = keyFile.Close()
		return nil, err
	}
	if err := keyFile.Close(); err != nil {
		return nil, err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// verifySelfSignedPeer checks a peer that presents a single self-signed
// certificate. Proof of possession of the key is performed by TLS; here the
// certificate must be within its validity window, carry the required
// extended key usage and verify under its own public key. Authorization is
// decided separately by key-id pinning.
func verifySelfSignedPeer(rawCerts [][]byte, usage x509.ExtKeyUsage, now time.Time) (*x509.Certificate, error) {
	if len(rawCerts) != 1 {
		return nil, fmt.Errorf("transport: pinned peer must present exactly one certificate, got %d", len(rawCerts))
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return nil, fmt.Errorf("transport: parse peer certificate: %w", err)
	}
	if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return nil, fmt.Errorf("transport: peer certificate outside validity window")
	}
	hasUsage := false
	for _, u := range cert.ExtKeyUsage {
		if u == usage {
			hasUsage = true
		}
	}
	if !hasUsage {
		return nil, fmt.Errorf("transport: peer certificate lacks required key usage")
	}
	switch cert.PublicKey.(type) {
	case *ecdsa.PublicKey, ed25519.PublicKey:
	default:
		return nil, fmt.Errorf("transport: unsupported peer key type %T", cert.PublicKey)
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		return nil, fmt.Errorf("transport: peer certificate is not self-signed by its key: %w", err)
	}
	return cert, nil
}

// pinnedServerVerifier returns a VerifyPeerCertificate callback for clients
// that pins the server to an exact key id.
func pinnedServerVerifier(pinnedKeyID string, selfSigned bool) func([][]byte, [][]*x509.Certificate) error {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		var leaf *x509.Certificate
		var err error
		switch {
		case selfSigned:
			leaf, err = verifySelfSignedPeer(rawCerts, x509.ExtKeyUsageServerAuth, time.Now())
		case len(rawCerts) == 0:
			err = fmt.Errorf("transport: server presented no certificate")
		default:
			leaf, err = x509.ParseCertificate(rawCerts[0])
		}
		if err != nil {
			return err
		}
		if got := KeyIDForCertificate(leaf); got != pinnedKeyID {
			return fmt.Errorf("transport: server key id %s does not match pinned key id %s", got, pinnedKeyID)
		}
		return nil
	}
}
