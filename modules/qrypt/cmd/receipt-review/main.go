package main

import (
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"aift.local/qrypt/qrypt"
)

const domain = "aift.explorer.receipt.v1"

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func reject(err error, label string) {
	if err == nil {
		panic("unexpected acceptance: " + label)
	}
	fmt.Println("PASS: rejected", label)
}

func review(message []byte, suite string) {
	identity, err := qrypt.NewIdentity(
		"test:explorer-receipt", suite,
	)
	must(err)
	defer identity.Destroy()

	dir, err := os.MkdirTemp("", "receipt-review-")
	must(err)
	defer os.RemoveAll(dir)

	private := filepath.Join(dir, "private.pem")
	public := filepath.Join(dir, "public.pem")

	must(os.WriteFile(
		private, identity.SignerPrivate, 0600,
	))

	must(os.WriteFile(
		public, identity.SignerPublic, 0600,
	))

	signature, err := qrypt.Sign(
		private, suite, domain, message,
	)
	must(err)

	must(qrypt.Verify(
		public, suite, domain,
		message, signature,
	))

	fmt.Println("PASS: valid receipt", suite)

	modified := append([]byte(nil), message...)
	modified[0] ^= 1

	reject(qrypt.Verify(
		public, suite, domain,
		modified, signature,
	), "modified receipt")

	reject(qrypt.Verify(
		public, suite, domain+".invalid",
		message, signature,
	), "incorrect domain")

	other, err := qrypt.NewIdentity(
		"test:incorrect-signer", suite,
	)
	must(err)
	defer other.Destroy()

	wrong := filepath.Join(dir, "wrong.pem")

	must(os.WriteFile(
		wrong, other.SignerPublic, 0600,
	))

	reject(qrypt.Verify(
		wrong, suite, domain,
		message, signature,
	), "incorrect signer")

	fmt.Println("SUITE_ACCEPTED=" + suite)
}

func main() {
	if len(os.Args) != 2 {
		panic("expected receipt path")
	}

	message, err := os.ReadFile(os.Args[1])
	must(err)

	if len(message) == 0 {
		panic("empty receipt")
	}

	digest := sha512.Sum384(message)

	fmt.Println(
		"RECEIPT_SHA384=" +
			hex.EncodeToString(digest[:]),
	)

	for _, suite := range []string{
		"ML-DSA-65",
		"ML-DSA-87",
		"SLH-DSA-SHA2-256s",
	} {
		review(message, suite)
	}

	fmt.Println("RECEIPT_SIGNING_TESTS_PASSED=true")
}
