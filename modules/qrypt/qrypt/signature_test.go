package qrypt

import (
	"path/filepath"
	"testing"
)

func testKeys(
	t *testing.T, suite string,
) (string, string) {

	t.Helper()

	dir := t.TempDir()
	private := filepath.Join(dir, "private.pem")
	public := filepath.Join(dir, "public.pem")

	if err := openssl(
		"genpkey", "-algorithm", suite,
		"-out", private,
	); err != nil {
		t.Fatal(err)
	}

	if err := openssl(
		"pkey", "-in", private,
		"-pubout", "-out", public,
	); err != nil {
		t.Fatal(err)
	}

	return private, public
}

func TestPQCSignatures(t *testing.T) {

	suites := []string{
		"ML-DSA-65",
		"ML-DSA-87",
		"SLH-DSA-SHA2-256s",
	}

	for _, suite := range suites {

		t.Run(suite, func(t *testing.T) {

			private, public := testKeys(t, suite)
			_, wrong := testKeys(t, suite)

			message := []byte("FractalHub acceptance")
			domain := "aift.fractalhub.test.v1"

			sig, err := Sign(
				private, suite, domain, message,
			)
			if err != nil {
				t.Fatal(err)
			}

			if err := Verify(
				public, suite, domain, message, sig,
			); err != nil {
				t.Fatal("valid signature rejected", err)
			}

			t.Log("PASS: Valid signature")

			if Verify(
				public, suite, domain,
				[]byte("tampered"), sig,
			) == nil {
				t.Fatal("tampered message accepted")
			}

			t.Log("PASS: Tampered message rejected")

			if Verify(
				wrong, suite, domain, message, sig,
			) == nil {
				t.Fatal("wrong signer accepted")
			}

			t.Log("PASS: Wrong signer rejected")

			if Verify(
				public, suite, "wrong-domain",
				message, sig,
			) == nil {
				t.Fatal("wrong context accepted")
			}

			t.Log("PASS: Context mismatch rejected")

			downgraded := sig
			downgraded.Suite = "Ed25519"

			if Verify(
				public, suite, domain,
				message, downgraded,
			) == nil {
				t.Fatal("downgrade accepted")
			}

			t.Log("PASS: Downgrade rejected")

			wrongSuite := "ML-DSA-65"
			if suite == wrongSuite {
				wrongSuite = "ML-DSA-87"
			}

			if _, err := Sign(
				private, wrongSuite, domain, message,
			); err == nil {
				t.Fatal("algorithm substitution accepted")
			}

			t.Log("PASS: Key algorithm mismatch rejected")

			sig.Value[0] ^= 1

			if Verify(
				public, suite, domain, message, sig,
			) == nil {
				t.Fatal("modified signature accepted")
			}

			t.Log("PASS: Modified signature rejected")
		})
	}
}
