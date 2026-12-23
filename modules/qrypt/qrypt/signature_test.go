package qrypt

import (
	"os"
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

// TestMLDSASeedOnlyInterop exercises explicit legacy export without changing
 // the original private key or removing the existing combined-format tests.
func TestMLDSASeedOnlyInterop(t *testing.T) {
	for _, suite := range []string{"ML-DSA-65", "ML-DSA-87"} {
		t.Run(suite, func(t *testing.T) {
			legacy, public := testKeys(t, suite)
			dir := t.TempDir()
			seed := filepath.Join(dir, "seed.pem")
			if err := openssl("pkey", "-in", legacy, "-provparam", "ml-dsa.output_formats=seed-only", "-out", seed); err != nil {
				t.Fatal(err)
			}
			message := []byte("Qrypt identity preservation")
			domain := "aift.qrypt.interop.v1"
			payload, err := signaturePayload(suite, domain, message)
			if err != nil {
				t.Fatal(err)
			}
			input := filepath.Join(dir, "payload")
			output := filepath.Join(dir, "signature")
			if err := os.WriteFile(input, payload, 0600); err != nil {
				t.Fatal(err)
			}
			sig, err := Sign(seed, suite, domain, message)
			if err != nil {
				t.Fatal(err)
			}
			if err := Verify(public, suite, domain, message, sig); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(output, sig.Value, 0600); err != nil {
				t.Fatal(err)
			}
			if err := openssl("pkeyutl", "-verify", "-rawin", "-pubin", "-inkey", public, "-in", input, "-sigfile", output); err != nil {
				t.Fatal(err)
			}
			if err := openssl("pkeyutl", "-sign", "-rawin", "-inkey", legacy, "-in", input, "-out", output); err != nil {
				t.Fatal(err)
			}
			sig.Value, err = os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if err := Verify(public, suite, domain, message, sig); err != nil {
				t.Fatal(err)
			}
		})
	}
}
