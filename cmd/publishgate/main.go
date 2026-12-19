package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

type setupResult struct {
	Principal string    `json:"principal"`
	LeaseID   string    `json:"leaseId"`
	Fencing   int64     `json:"fencing"`
	Scope     string    `json:"scope"`
	Revision  string    `json:"revision"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: publishgate <setup|verify|record> [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "setup":
		setup()
	case "verify":
		verify()
	case "record":
		record()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func setup() {
	store := flag.String("store", "", "monolithic0de store directory")
	principal := flag.String("principal", "founder:publish", "founder principal")
	scope := flag.String("scope", "", "exact publication scope")
	revision := flag.String("revision", "", "exact commit revision")
	operation := flag.String("operation", "git:push", "operation")
	out := flag.String("out", "", "lease output JSON")
	flag.CommandLine.Parse(os.Args[2:])
	if *store == "" || *scope == "" || *revision == "" || *out == "" {
		fatal("setup requires --store, --scope, --revision and --out")
	}
	s, err := monolithic0de.Open(*store, time.Now)
	if err != nil {
		fatal(err)
	}
	if _, _, err := s.InitIssuer(); err != nil {
		fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fatal(err)
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		fatal(err)
	}
	tokenB64 := base64.RawURLEncoding.EncodeToString(token)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	if _, err := s.EnrollPrincipal(*principal, "founder", *principal, pubB64, monolithic0de.HashToken(tokenB64), "founder:local"); err != nil {
		fatal(err)
	}
	if _, _, err := s.GrantDelegation(*principal, []string{*scope}, []string{*operation}, 600*time.Second, 0, "founder:local", "publication-gate"); err != nil {
		fatal(err)
	}
	l, _, _, err := s.AcquireAuthenticated(*principal, monolithic0de.AcquireV2Request{
		Scope:      *scope,
		Revision:   *revision,
		Operations: []string{*operation},
		Executing:  true,
	})
	if err != nil {
		fatal(err)
	}
	res := setupResult{
		Principal: *principal, LeaseID: l.ID, Fencing: l.Fencing,
		Scope: *scope, Revision: *revision, ExpiresAt: l.ExpiresAt,
	}
	data, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(*out, data, 0600); err != nil {
		fatal(err)
	}
	fmt.Printf("lease=%s fencing=%d expires=%s\n", l.ID, l.Fencing, l.ExpiresAt.Format(time.RFC3339Nano))
	_ = priv
}

func verify() {
	store := flag.String("store", "", "store directory")
	principal := flag.String("principal", "", "principal")
	leaseID := flag.String("lease-id", "", "lease ID")
	fencing := flag.Int64("fencing", 0, "fencing")
	scope := flag.String("scope", "", "scope")
	revision := flag.String("revision", "", "revision")
	operation := flag.String("operation", "git:push", "operation")
	flag.CommandLine.Parse(os.Args[2:])
	s, err := monolithic0de.Open(*store, time.Now)
	if err != nil {
		fatal(err)
	}
	l, err := s.ValidateLease(*principal, *leaseID, *fencing, *scope, *revision, *operation)
	if err != nil {
		fatal(err)
	}
	out := map[string]any{"ok": true, "leaseId": l.ID, "fencing": l.Fencing, "expiresAt": l.ExpiresAt, "scope": l.Scope, "revision": l.Revision}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

func record() {
	store := flag.String("store", "", "store directory")
	principal := flag.String("principal", "", "principal")
	leaseID := flag.String("lease-id", "", "lease ID")
	fencing := flag.Int64("fencing", 0, "fencing")
	revision := flag.String("revision", "", "revision")
	kind := flag.String("kind", "publication", "evidence kind")
	digest := flag.String("digest", "", "sha256 digest")
	summary := flag.String("summary", "", "summary")
	result := flag.String("result", "success", "result")
	flag.CommandLine.Parse(os.Args[2:])
	s, err := monolithic0de.Open(*store, time.Now)
	if err != nil {
		fatal(err)
	}
	e, rc, err := s.PublishEvidence(*principal, monolithic0de.EvidenceRequest{
		LeaseID: *leaseID, Fencing: *fencing, Kind: *kind, Digest: *digest,
		URI: "git:" + *revision, Summary: fmt.Sprintf("%s: %s", *summary, *result), Visibility: "public",
	})
	if err != nil {
		fatal(err)
	}
	_ = e
	out := map[string]any{"ok": true, "receipt": rc}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

func fatal(v any) {
	fmt.Fprintln(os.Stderr, "publishgate:", v)
	os.Exit(1)
}
