package isbnativesigner

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

type vectors struct {
	Lifecycle []struct {
		Entry json.RawMessage `json:"entry"`
		Bytes string          `json:"bytes"`
	} `json:"lifecycle"`
	Receipt struct {
		Anchor              string         `json:"anchor"`
		Record              map[string]any `json:"record"`
		AuthorizationDigest string         `json:"authorizationDigest"`
		Bytes               string         `json:"bytes"`
	} `json:"receipt"`
}

func loadVectors(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/js-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The Go encodings must equal the booksmith-ai registry.mjs encodings byte for byte.
func TestGoldenVectorsMatchJavaScript(t *testing.T) {
	v := loadVectors(t)
	for i, l := range v.Lifecycle {
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(l.Entry))
		dec.UseNumber()
		if err := dec.Decode(&e); err != nil {
			t.Fatal(err)
		}
		got, err := LifecycleBytes(e)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != l.Bytes {
			t.Fatalf("lifecycle vector %d differs:\n got %s\nwant %s", i, got, l.Bytes)
		}
	}
	r := v.Receipt.Record
	authJSON, _ := json.Marshal(r["authorization"])
	var auth monolithic0de.Receipt
	if err := json.Unmarshal(authJSON, &auth); err != nil {
		t.Fatal(err)
	}
	n := func(k string) int64 { x, _ := r[k].(json.Number).Int64(); return x }
	got, digest, err := ReceiptBytes(r["namespace"].(string), v.Receipt.Anchor, r["keyId"].(string), r["artifactId"].(string), r["sha256"].(string),
		n("bytes"), r["location"].(string), n("issuedAt"), r["nonce"].(string), &auth)
	if err != nil {
		t.Fatal(err)
	}
	if digest != v.Receipt.AuthorizationDigest {
		t.Fatalf("authorization digest %s, want %s", digest, v.Receipt.AuthorizationDigest)
	}
	if string(got) != v.Receipt.Bytes {
		t.Fatalf("receipt bytes differ:\n got %s\nwant %s", got, v.Receipt.Bytes)
	}
}

func TestInitAndLoadCustodyGuards(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(filepath.Join(repo, "keys")); !errors.Is(err, ErrKeyInGitTree) {
		t.Fatalf("git tree: %v", err)
	}
	dir := filepath.Join(base, "signer")
	s, err := Init(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.PEM, "BEGIN PUBLIC KEY") || len(s.KeyID) != 64 {
		t.Fatalf("public identity: %q %q", s.KeyID, s.PEM)
	}
	if _, err := Init(dir); err == nil {
		t.Fatal("Init must never overwrite an existing key")
	}
	again, err := Load(dir)
	if err != nil || again.KeyID != s.KeyID {
		t.Fatalf("load: %v", err)
	}
	if err := os.Chmod(filepath.Join(dir, keyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, ErrKeyPermissions) {
		t.Fatalf("loose permissions: %v", err)
	}
}

func TestProveOnlyItsOwnKeyRegistration(t *testing.T) {
	s, err := Init(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	mk := func(kind, keyID, role string) *Proposal {
		return &Proposal{Profile: ProposalProfile, TrustAnchor: strings.Repeat("c", 64), Entry: Entry{Namespace: "INFINITARIAN", Revision: "14",
			Previous: strings.Repeat("a", 64), Kind: kind, Native: "Genesis", Record: map[string]any{"keyId": keyID, "publicKey": s.PEM, "role": role,
				"authorization": map[string]any{"keyId": strings.Repeat("c", 64)}, "idempotencyKey": "key-register-x"}}}
	}
	p := mk("key-register", s.KeyID, "owner")
	if err := s.Prove(p); err != nil {
		t.Fatal(err)
	}
	msg, _ := LifecycleBytes(p.Entry)
	sig, _ := base64.RawURLEncoding.DecodeString(p.Entry.Record["proof"].(string))
	if !ed25519.Verify(s.priv.Public().(ed25519.PublicKey), msg, sig) {
		t.Fatal("proof does not verify")
	}
	if err := s.Prove(mk("key-register", strings.Repeat("d", 64), "owner")); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("other key: %v", err)
	}
	if err := s.Prove(mk("key-register", s.KeyID, "root")); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("root role: %v", err)
	}
	if err := s.Prove(mk("receipt", s.KeyID, "owner")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("receipt kind: %v", err)
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func leasedStore(t *testing.T, digest string, ops ...string) (*monolithic0de.Store, *monolithic0de.Lease, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)}
	st, err := monolithic0de.Open(t.TempDir(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.InitIssuer(); err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := st.EnrollPrincipal("service:isbnative-signer", "service", "ISBNative signer", base64.StdEncoding.EncodeToString(pub), monolithic0de.HashToken("t"), "founder:steward"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GrantDelegation("service:isbnative-signer", []string{"isbnative:INFINITARIAN/receipts"}, ops, 0, 0, "founder:steward", "test"); err != nil {
		t.Fatal(err)
	}
	l, _, _, err := st.AcquireAuthenticated("service:isbnative-signer", monolithic0de.AcquireV2Request{RequestID: "r1", Scope: "isbnative:INFINITARIAN/receipts",
		Revision: "sha256:" + digest, Operations: ops, Executing: true})
	if err != nil {
		t.Fatal(err)
	}
	return st, l, c
}

func TestSignReceiptOnlyInsideAMonolithic0deLease(t *testing.T) {
	s, err := Init(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("exact artifact bytes")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	st, l, c := leasedStore(t, digest, SignOperation)
	req := ReceiptRequest{Principal: "service:isbnative-signer", LeaseID: l.ID, Fencing: l.Fencing, Namespace: "INFINITARIAN", Anchor: strings.Repeat("f", 64),
		ArtifactID: "IP-AETHERION-2026-0001-E01-PDF-A" + strings.ToUpper(digest[:12]), SHA256: digest, Bytes: int64(len(data)),
		Location: "https://aifreedomtrust.com/books/a.pdf", Data: data}

	p, err := s.SignReceipt(st, req, c.now())
	if err != nil {
		t.Fatal(err)
	}
	rec := p.Entry.Record
	authJSON, _ := json.Marshal(rec["authorization"])
	var auth monolithic0de.Receipt
	if err := json.Unmarshal(authJSON, &auth); err != nil {
		t.Fatal(err)
	}
	_, issuerPub, _ := st.IssuerPublicKey()
	if err := monolithic0de.VerifyReceipt(auth, issuerPub); err != nil {
		t.Fatalf("authorization receipt: %v", err)
	}
	if auth.Operation != SignOperation || auth.Revision != "sha256:"+digest || auth.Type != "authorization" {
		t.Fatalf("authorization fields: %+v", auth)
	}
	issued, _ := rec["issuedAt"].(json.Number).Int64()
	msg, _, err := ReceiptBytes("INFINITARIAN", req.Anchor, s.KeyID, req.ArtifactID, digest, req.Bytes, req.Location, issued, rec["nonce"].(string), &auth)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(rec["signature"].(string))
	if !ed25519.Verify(s.priv.Public().(ed25519.PublicKey), msg, sig) {
		t.Fatal("receipt signature does not verify")
	}

	// Another file cannot borrow the lease: its revision is this file's digest.
	other := req
	other.Data = []byte("different bytes!!!!!")
	osum := sha256.Sum256(other.Data)
	other.SHA256 = hex.EncodeToString(osum[:])
	if _, err := s.SignReceipt(st, other, c.now()); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("other digest: %v", err)
	}
	// Bytes that do not match the requested digest are refused before Monolithic0de is asked.
	bad := req
	bad.Data = []byte("tampered artifact by")
	if _, err := s.SignReceipt(st, bad, c.now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("data mismatch: %v", err)
	}
	// Stale fencing and an expired lease sign nothing.
	stale := req
	stale.Fencing = l.Fencing + 1
	if _, err := s.SignReceipt(st, stale, c.now()); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("stale fencing: %v", err)
	}
	c.t = c.t.Add(11 * time.Minute)
	if _, err := s.SignReceipt(st, req, c.now()); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("expired lease: %v", err)
	}
}

func TestSignReceiptNeedsTheSignOperation(t *testing.T) {
	s, _ := Init(filepath.Join(t.TempDir(), "s"))
	digest := strings.Repeat("ab", 32)
	st, l, c := leasedStore(t, digest, "isbnative:other")
	_, err := s.SignReceipt(st, ReceiptRequest{Principal: "service:isbnative-signer", LeaseID: l.ID, Fencing: l.Fencing, Namespace: "INFINITARIAN",
		Anchor: strings.Repeat("f", 64), ArtifactID: "IP-X-2026-0001-E01-PDF-AABABABABABAB", SHA256: digest, Bytes: 10, Location: "https://x.org/a"}, c.now())
	if !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("operation not delegated: %v", err)
	}
}
