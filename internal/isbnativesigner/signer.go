// Package isbnativesigner is the Federation's ISBNative publication signer.
//
// It holds the Federation signer key (ISBNative role "owner") in protected
// storage on the signer host and signs only:
//
//   - proof-of-possession for its own key-register / key-rotate proposals, and
//   - ISBNative receipt v2 statements, each inside a Monolithic0de ULP-002
//     lease that authorizes operation "isbnative:sign-receipt" for the exact
//     artifact digest (lease revision "sha256:<digest>").
//
// It never signs on its own initiative, never exports the private key, and never
// holds the founder's root key. The ISBNative journal, its verifier and the
// custody procedures live in booksmith-ai (scripts/isbnative,
// docs/infinitarian-press/ISBNATIVE-SIGNING-AUTHORITY.md). The byte formats here
// must match scripts/isbnative/registry.mjs exactly; testdata/js-vectors.json
// holds golden vectors produced by that implementation.
package isbnativesigner

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

const (
	AuthorityProfile = "aift.isbnative.authority.v1"
	ReceiptProfile   = "aift.isbnative.receipt.v2"
	ProposalProfile  = "aift.isbnative.proposal.v1"
	SignOperation    = "isbnative:sign-receipt"
	keyFile          = "signer.ed25519"
)

var (
	ErrKeyInGitTree   = errors.New("isbnativesigner: refusing to keep the signer key inside a git work tree")
	ErrKeyPermissions = errors.New("isbnativesigner: signer key directory must be 0700 and key file 0600")
	ErrWrongKey       = errors.New("isbnativesigner: proposal names a different key")
	ErrNotAuthorized  = errors.New("isbnativesigner: Monolithic0de did not authorize this signature")
	ErrInvalid        = errors.New("isbnativesigner: invalid request")

	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	nsRe      = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,15}$`)
	artRe     = regexp.MustCompile(`^IP-[A-Z0-9-]{4,120}$`)
	unsafeStr = regexp.MustCompile("[\u2028\u2029]")
)

// Signer is a loaded signer key. The private key never leaves this value.
type Signer struct {
	priv  ed25519.PrivateKey
	KeyID string // SHA-256 of the DER SubjectPublicKeyInfo, as in ISBNative
	PEM   string // SPKI public key PEM
}

func insideGitTree(dir string) bool {
	d, _ := filepath.Abs(dir)
	for {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		up := filepath.Dir(d)
		if up == d {
			return false
		}
		d = up
	}
}

func publicIdentity(pub ed25519.PublicKey) (string, string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// Init creates the signer key on this host. It is an explicit operator action,
// refuses to overwrite, refuses git work trees, and returns only public data.
func Init(dir string) (*Signer, error) {
	if insideGitTree(dir) {
		return nil, ErrKeyInGitTree
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, keyFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write([]byte(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n")); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	id, p, err := publicIdentity(pub)
	if err != nil {
		return nil, err
	}
	return &Signer{priv: priv, KeyID: id, PEM: p}, nil
}

// Load opens an existing signer key after checking its location and permissions.
func Load(dir string) (*Signer, error) {
	if insideGitTree(dir) {
		return nil, ErrKeyInGitTree
	}
	di, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, keyFile)
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if di.Mode().Perm()&0o077 != 0 || fi.Mode().Perm()&0o077 != 0 {
		return nil, ErrKeyPermissions
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: signer key corrupt", ErrInvalid)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	id, p, err := publicIdentity(priv.Public().(ed25519.PublicKey))
	if err != nil {
		return nil, err
	}
	return &Signer{priv: priv, KeyID: id, PEM: p}, nil
}

// ---------------------------------------------------------------------------
// JavaScript-compatible encodings (JSON.stringify and the ISBNative canonical form).

func jsString(s string) (string, error) {
	if !utf8.ValidString(s) || unsafeStr.MatchString(s) {
		return "", fmt.Errorf("%w: string not representable identically in JS", ErrInvalid)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// Canonical reproduces registry.mjs canonical(): sorted object keys, safe
// integers only, no undefined. (NFC is checked by the journal writer on apply.)
func Canonical(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	case json.Number:
		if !regexp.MustCompile(`^-?(0|[1-9][0-9]{0,15})$`).MatchString(x.String()) {
			return "", fmt.Errorf("%w: non-integer number", ErrInvalid)
		}
		return x.String(), nil
	case string:
		return jsString(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			s, err := Canonical(e)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return "[" + strings.Join(parts, ",") + "]", nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys) // JS sorts by UTF-16 code units; keys here are ASCII
		parts := make([]string, len(keys))
		for i, k := range keys {
			ks, err := jsString(k)
			if err != nil {
				return "", err
			}
			vs, err := Canonical(x[k])
			if err != nil {
				return "", err
			}
			parts[i] = ks + ":" + vs
		}
		return "{" + strings.Join(parts, ",") + "}", nil
	}
	return "", fmt.Errorf("%w: unsupported type %T", ErrInvalid, v)
}

func jsArray(items ...any) (string, error) {
	parts := make([]string, len(items))
	for i, it := range items {
		switch x := it.(type) {
		case nil:
			parts[i] = "null"
		case string:
			s, err := jsString(x)
			if err != nil {
				return "", err
			}
			parts[i] = s
		case int64:
			parts[i] = fmt.Sprint(x)
		case json.Number:
			parts[i] = x.String()
		default:
			return "", fmt.Errorf("%w: unsupported array item %T", ErrInvalid, it)
		}
	}
	return "[" + strings.Join(parts, ",") + "]", nil
}

// Entry is an ISBNative journal entry proposal as authority.mjs writes it.
type Entry struct {
	Namespace string         `json:"namespace"`
	Revision  json.Number    `json:"revision"`
	Previous  string         `json:"previous"`
	Kind      string         `json:"kind"`
	Native    string         `json:"native"`
	Record    map[string]any `json:"record"`
}

// Proposal is the authority.mjs proposal envelope.
type Proposal struct {
	Profile     string `json:"profile"`
	TrustAnchor string `json:"trustAnchor"`
	Entry       Entry  `json:"entry"`
}

// LifecycleBytes reproduces registry.mjs lifecycleBytes().
func LifecycleBytes(e Entry) ([]byte, error) {
	rest := map[string]any{}
	for k, v := range e.Record {
		if k == "proof" || k == "authorization" {
			continue
		}
		rest[k] = v
	}
	if a, ok := e.Record["authorization"].(map[string]any); ok && a != nil {
		rest["authorization"] = map[string]any{"keyId": a["keyId"]}
	}
	c, err := Canonical(rest)
	if err != nil {
		return nil, err
	}
	s, err := jsArray(AuthorityProfile, e.Namespace, e.Revision, e.Previous, e.Kind, c)
	return []byte(s), err
}

// ParseProposal decodes a proposal keeping integers exact.
func ParseProposal(data []byte) (*Proposal, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var p Proposal
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if p.Profile != ProposalProfile {
		return nil, fmt.Errorf("%w: proposal profile", ErrInvalid)
	}
	return &p, nil
}

// Prove adds this signer's proof-of-possession to a key-register or key-rotate
// proposal that registers this very key. It signs nothing else.
func (s *Signer) Prove(p *Proposal) error {
	if p.Entry.Kind != "key-register" && p.Entry.Kind != "key-rotate" {
		return fmt.Errorf("%w: only key-register or key-rotate proposals", ErrInvalid)
	}
	if p.Entry.Record["keyId"] != s.KeyID || p.Entry.Record["role"] == "root" || p.Entry.Record["role"] == "recovery" {
		return ErrWrongKey
	}
	msg, err := LifecycleBytes(p.Entry)
	if err != nil {
		return err
	}
	p.Entry.Record["proof"] = base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.priv, msg))
	return nil
}

// ReceiptRequest asks for one receipt, under one Monolithic0de lease.
type ReceiptRequest struct {
	Principal  string // FIAM/FUIP principal holding the lease
	LeaseID    string
	Fencing    int64
	Scope      string // default "isbnative:<namespace>/receipts"
	Namespace  string
	Anchor     string // the journal's pinned trust anchor
	ArtifactID string
	SHA256     string
	Bytes      int64
	Location   string
	Data       []byte // optional: the artifact itself, checked against SHA256/Bytes
}

// ReceiptBytes reproduces registry.mjs receiptBytesV2() given the Go-encoded
// Monolithic0de authorization (nil when none).
func ReceiptBytes(namespace, anchor, keyID, artifactID, sha string, size int64, location string, issuedAt int64, nonce string, auth *monolithic0de.Receipt) ([]byte, string, error) {
	var digest any
	ds := ""
	if auth != nil {
		raw, err := json.Marshal(auth) // Go's encoding is what registry.mjs reproduces
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(raw)
		ds = hex.EncodeToString(sum[:])
		digest = ds
	}
	s, err := jsArray(ReceiptProfile, namespace, anchor, keyID, artifactID, sha, size, location, issuedAt, nonce, digest)
	return []byte(s), ds, err
}

// SignReceipt asks Monolithic0de to authorize the signature (lease, fencing,
// delegation, operation and exact digest), then signs receipt v2 and returns a
// proposal ready for `authority.mjs apply`. Denied requests sign nothing.
func (s *Signer) SignReceipt(store *monolithic0de.Store, req ReceiptRequest, now time.Time) (*Proposal, error) {
	if !nsRe.MatchString(req.Namespace) || !hex64.MatchString(req.Anchor) || !artRe.MatchString(req.ArtifactID) || !hex64.MatchString(req.SHA256) ||
		req.Bytes <= 0 || !strings.HasPrefix(req.Location, "https://") || req.Principal == "" || req.LeaseID == "" {
		return nil, ErrInvalid
	}
	if req.Data != nil {
		sum := sha256.Sum256(req.Data)
		if int64(len(req.Data)) != req.Bytes || hex.EncodeToString(sum[:]) != req.SHA256 {
			return nil, fmt.Errorf("%w: artifact bytes do not match the requested digest", ErrInvalid)
		}
	}
	scope := req.Scope
	if scope == "" {
		scope = "isbnative:" + req.Namespace + "/receipts"
	}
	d, auth, err := store.AuthorizeTransaction(req.Principal, monolithic0de.TransactionRequest{
		LeaseID: req.LeaseID, Fencing: req.Fencing, Scope: scope, Revision: "sha256:" + req.SHA256, Operation: SignOperation})
	if err != nil {
		return nil, err
	}
	if !d.Allowed || auth == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, d.Reason)
	}
	n := make([]byte, 16)
	if _, err := rand.Read(n); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(n)
	issuedAt := now.Unix()
	msg, _, err := ReceiptBytes(req.Namespace, req.Anchor, s.KeyID, req.ArtifactID, req.SHA256, req.Bytes, req.Location, issuedAt, nonce, auth)
	if err != nil {
		return nil, err
	}
	authJSON, _ := json.Marshal(auth)
	var authMap map[string]any
	dec := json.NewDecoder(bytes.NewReader(authJSON))
	dec.UseNumber()
	if err := dec.Decode(&authMap); err != nil {
		return nil, err
	}
	rec := map[string]any{
		"version": json.Number("2"), "namespace": req.Namespace, "keyId": s.KeyID, "artifactId": req.ArtifactID,
		"sha256": req.SHA256, "bytes": json.Number(fmt.Sprint(req.Bytes)), "location": req.Location,
		"issuedAt": json.Number(fmt.Sprint(issuedAt)), "nonce": nonce, "authorization": authMap,
		"signature":      base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.priv, msg)),
		"idempotencyKey": "receipt-" + nonce,
	}
	return &Proposal{Profile: ProposalProfile, TrustAnchor: req.Anchor,
		Entry: Entry{Namespace: req.Namespace, Revision: json.Number("0"), Previous: strings.Repeat("0", 64), Kind: "receipt", Native: "Witness", Record: rec}}, nil
}
