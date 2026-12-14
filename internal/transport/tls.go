package transport

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// CA is a local federation certificate authority used for enrollment and
// verification. Production deployments should replace this with their
// approved PKI; the code keeps the same certificate interfaces.
type CA struct {
	Cert    *x509.Certificate
	Key     *ecdsa.PrivateKey
	CertPEM []byte
	KeyPEM  []byte
}

// CreateCA generates a local CA and writes ca.crt/ca.key into dir.
func CreateCA(dir, commonName string, ttl time.Duration) (*CA, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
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
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(ttl),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyPEM, err := marshalledPrivateKey(key)
	if err != nil {
		return nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), caPEM, 0644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.key"), keyPEM, 0600); err != nil {
		return nil, err
	}
	return &CA{Cert: cert, Key: key, CertPEM: caPEM, KeyPEM: keyPEM}, nil
}

// LoadCA loads a previously generated CA.
func LoadCA(dir string) (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		return nil, err
	}
	cert, err := ParseCertificatePEM(certPEM)
	if err != nil {
		return nil, err
	}
	key, err := parsePrivateKeyPEM(keyPEM)
	if err != nil {
		return nil, err
	}
	return &CA{Cert: cert, Key: key, CertPEM: certPEM, KeyPEM: keyPEM}, nil
}

// Enroll generates a new key and a client certificate for nodeID, writing
// keyPath (0600) and certPath (0644).
func Enroll(ca *CA, nodeID, certPath, keyPath string, ttl time.Duration) (*x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	cert, err := EnrollKey(ca, nodeID, key, ttl)
	if err != nil {
		return nil, err
	}
	if err := writePrivateKey(key, keyPath); err != nil {
		return nil, err
	}
	if err := writeCertificate(cert, certPath); err != nil {
		return nil, err
	}
	return cert, nil
}

// EnrollKey signs a client certificate for an existing private key.
func EnrollKey(ca *CA, nodeID string, key *ecdsa.PrivateKey, ttl time.Duration) (*x509.Certificate, error) {
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: nodeID},
		NotBefore:             time.Now().Add(-5 * time.Minute),
		NotAfter:              time.Now().Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// CreateServerCert signs a server certificate for the given IP/DNS names.
func CreateServerCert(ca *CA, commonName string, ips []net.IP, dns []string, ttl time.Duration) (*ecdsa.PrivateKey, *x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           ips,
		DNSNames:              dns,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return key, cert, nil
}

func newSerial() (*big.Int, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(buf[:]), nil
}

// ParseCertificatePEM parses a PEM-encoded certificate.
func ParseCertificatePEM(pemBytes []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("transport: invalid certificate PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func parsePrivateKeyPEM(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("transport: invalid private key PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		var ok bool
		key, ok = parsed.(*ecdsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("transport: private key is not EC")
		}
	}
	return key, nil
}

func marshalledPrivateKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func writePrivateKey(key *ecdsa.PrivateKey, path string) error {
	pemBytes, err := marshalledPrivateKey(key)
	if err != nil {
		return err
	}
	return os.WriteFile(path, pemBytes, 0600)
}

func writeCertificate(cert *x509.Certificate, path string) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0644)
}

// KeyIDForCertificate derives the 64-hex key id used by the nervous store:
// sha256 over the certificate's subject public key info.
func KeyIDForCertificate(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return fmt.Sprintf("%x", sum[:])
}

type revocationFile struct {
	Serials []string `json:"serials"`
}

// RevocationChecker reads a JSON file of revoked certificate serials on every
// check so revocations take effect for new connections without restarting the
// server.
type RevocationChecker struct {
	path    string
	mu      sync.RWMutex
	serials map[string]bool
}

// LoadRevocations loads a revocation list; a missing file means no revocations.
func LoadRevocations(path string) (*RevocationChecker, error) {
	checker := &RevocationChecker{path: path, serials: map[string]bool{}}
	if err := checker.reload(); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return checker, nil
}

func (r *RevocationChecker) reload() error {
	data, err := os.ReadFile(r.path)
	if err != nil {
		return err
	}
	var file revocationFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("transport: parse revocation list: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serials = map[string]bool{}
	for _, serial := range file.Serials {
		r.serials[serial] = true
	}
	return nil
}

// Revoked reports whether the certificate serial is revoked. A corrupt or
// unreadable non-missing revocation file fails closed (revoked).
func (r *RevocationChecker) Revoked(cert *x509.Certificate) bool {
	if err := r.reload(); err != nil {
		return !os.IsNotExist(err)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.serials[fmt.Sprintf("%x", cert.SerialNumber)]
}

// Revoke adds a certificate serial to the revocation file atomically.
func Revoke(path string, cert *x509.Certificate) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	checker, err := LoadRevocations(path)
	if err != nil {
		return err
	}
	checker.mu.Lock()
	defer checker.mu.Unlock()
	checker.serials[fmt.Sprintf("%x", cert.SerialNumber)] = true
	serials := make([]string, 0, len(checker.serials))
	for serial := range checker.serials {
		serials = append(serials, serial)
	}
	sort.Strings(serials)
	payload, err := json.Marshal(revocationFile{Serials: serials})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
