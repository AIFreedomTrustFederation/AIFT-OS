// isbnative-signer is the Federation's ISBNative publication signer, run on the
// signer host chosen by the founder (the Hermes host). The signer key stays in
// protected storage there; AI agents never receive it. Every receipt signature
// needs a Monolithic0de ULP-002 lease for the exact artifact digest.
//
//	isbnative-signer init  --key-dir DIR
//	isbnative-signer show  --key-dir DIR
//	isbnative-signer prove --key-dir DIR --proposal FILE            # this key's own key-register/key-rotate proof
//	isbnative-signer sign  --key-dir DIR --store M0_STORE --principal ID --lease-id ID --fencing N \
//	                       --namespace NS --anchor HEX --artifact-id ID --sha256 HEX --bytes N \
//	                       --location https://... [--file PATH] --out FILE
//
// Output of sign is an aift.isbnative.proposal.v1 file for booksmith-ai's
// `scripts/isbnative/authority.mjs apply --lease-authority ...`.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/isbnativesigner"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func main() {
	if len(os.Args) < 2 {
		fatal("usage: isbnative-signer <init|show|prove|sign> [flags]")
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	keyDir := fs.String("key-dir", "", "signer key directory (0700, outside any repository)")
	proposal := fs.String("proposal", "", "proposal file (prove)")
	store := fs.String("store", "", "Monolithic0de store directory")
	principal := fs.String("principal", "", "FIAM/FUIP principal holding the lease")
	leaseID := fs.String("lease-id", "", "Monolithic0de lease id")
	fencing := fs.Int64("fencing", 0, "lease fencing token")
	scope := fs.String("scope", "", "lease scope (default isbnative:<NS>/receipts)")
	ns := fs.String("namespace", "INFINITARIAN", "ISBNative namespace")
	anchor := fs.String("anchor", "", "journal trust anchor fingerprint")
	artifact := fs.String("artifact-id", "", "ISBNative artifact id")
	digest := fs.String("sha256", "", "exact artifact SHA-256")
	size := fs.Int64("bytes", 0, "exact artifact byte length")
	location := fs.String("location", "", "https delivery location")
	file := fs.String("file", "", "artifact file to check against --sha256/--bytes")
	out := fs.String("out", "", "output proposal file (sign)")
	_ = fs.Parse(os.Args[2:])
	if *keyDir == "" {
		fatal("--key-dir is required")
	}
	switch os.Args[1] {
	case "init":
		s, err := isbnativesigner.Init(*keyDir)
		check(err)
		emit(map[string]any{"keyId": s.KeyID, "publicKey": s.PEM, "role": "owner", "next": "Publish only keyId and publicKey. The founder's root key authorizes this signer in the journal."})
	case "show":
		s, err := isbnativesigner.Load(*keyDir)
		check(err)
		emit(map[string]any{"keyId": s.KeyID, "publicKey": s.PEM})
	case "prove":
		s, err := isbnativesigner.Load(*keyDir)
		check(err)
		raw, err := os.ReadFile(*proposal)
		check(err)
		p, err := isbnativesigner.ParseProposal(raw)
		check(err)
		check(s.Prove(p))
		write(*proposal, p)
		fmt.Println("proof added for", s.KeyID)
	case "sign":
		s, err := isbnativesigner.Load(*keyDir)
		check(err)
		st, err := monolithic0de.Open(*store, time.Now)
		check(err)
		var data []byte
		if *file != "" {
			data, err = os.ReadFile(*file)
			check(err)
		}
		p, err := s.SignReceipt(st, isbnativesigner.ReceiptRequest{Principal: *principal, LeaseID: *leaseID, Fencing: *fencing, Scope: *scope,
			Namespace: *ns, Anchor: *anchor, ArtifactID: *artifact, SHA256: *digest, Bytes: *size, Location: *location, Data: data}, time.Now())
		check(err)
		if *out == "" {
			fatal("--out is required")
		}
		write(*out, p)
		fmt.Println("receipt proposal written; apply it with authority.mjs apply --lease-authority")
	default:
		fatal("unknown command " + os.Args[1])
	}
}

func write(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	check(err)
	check(os.WriteFile(path, append(b, '\n'), 0o644))
}

func emit(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func check(err error) {
	if err != nil {
		fatal(err.Error())
	}
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "isbnative-signer:", msg)
	os.Exit(1)
}
