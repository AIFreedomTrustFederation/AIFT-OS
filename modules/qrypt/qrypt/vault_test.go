package qrypt

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSovereignVault(t *testing.T) {

	suites := []string{
		"ML-DSA-65",
		"ML-DSA-87",
		"SLH-DSA-SHA2-256s",
	}

	for _, suite := range suites {
		t.Run(suite, func(t *testing.T) {

			const holder = "node:acceptance-test"
			const context = "tenant:test/recovery"

			identity, err := NewIdentity(holder, suite)
			if err != nil {
				t.Fatal(err)
			}
			defer identity.Destroy()

			id, err := identity.KeyID()
			if err != nil {
				t.Fatal(err)
			}

			recovery, err := GenerateRecoveryKey()
			if err != nil {
				t.Fatal(err)
			}
			defer clear(recovery)

			dir := t.TempDir()
			private := filepath.Join(dir, "signer.pem")
			public := filepath.Join(dir, "public.pem")
			vaultPath := filepath.Join(dir, "identity.vault")

			if err := os.WriteFile(
				private, identity.SignerPrivate, 0600,
			); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(
				public, identity.SignerPublic, 0600,
			); err != nil {
				t.Fatal(err)
			}

			key, err := identity.EncryptionKey()
			if err != nil {
				t.Fatal(err)
			}

			message := []byte(
				"Federation recovery acceptance",
			)

			object, err := SealObject(
				key.EncapsulationKey(),
				private, holder, suite,
				context, message,
			)
			if err != nil {
				t.Fatal(err)
			}

			address, err := ContentAddress(object)
			if err != nil {
				t.Fatal(err)
			}

			vault, err := ProtectIdentity(
				identity, recovery,
			)
			if err != nil {
				t.Fatal(err)
			}

			if err := SaveVault(
				vaultPath, vault,
			); err != nil {
				t.Fatal(err)
			}

			t.Log("PASS: Encrypted vault persisted")

			if err := SaveVault(
				vaultPath, vault,
			); err == nil {
				t.Fatal("existing vault overwritten")
			}

			t.Log("PASS: Accidental overwrite rejected")

			raw, err := os.ReadFile(vaultPath)
			if err != nil {
				t.Fatal(err)
			}

			if bytes.Contains(
				raw, identity.SignerPrivate,
			) || bytes.Contains(
				raw, identity.KEMSeed,
			) {
				t.Fatal("plaintext key detected")
			}

			t.Log("PASS: No raw key bytes in vault")

			identity.Destroy()
			key = nil

			if err := os.Remove(private); err != nil {
				t.Fatal(err)
			}

			loaded, err := LoadVault(vaultPath)
			if err != nil {
				t.Fatal(err)
			}

			restored, err := RecoverIdentity(
				loaded, recovery, holder, id,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Destroy()

			restoredID, err := restored.KeyID()
			if err != nil || restoredID != id {
				t.Fatal("identity recovery mismatch")
			}

			t.Log("PASS: Persistent identity recovered")

			restoredKey, err :=
				restored.EncryptionKey()
			if err != nil {
				t.Fatal(err)
			}

			plaintext, err := OpenObject(
				restoredKey, object, public,
				holder, suite, context, address,
			)

			if err != nil ||
				!bytes.Equal(plaintext, message) {
				t.Fatal("historical object recovery failed", err)
			}

			t.Log("PASS: Historical encrypted object recovered")

			if err := os.WriteFile(
				private, restored.SignerPrivate, 0600,
			); err != nil {
				t.Fatal(err)
			}

			signature, err := Sign(
				private, suite,
				"aift.recovery.test", message,
			)
			if err != nil {
				t.Fatal(err)
			}

			if err := Verify(
				public, suite,
				"aift.recovery.test",
				message, signature,
			); err != nil {
				t.Fatal(err)
			}

			t.Log("PASS: Recovered signer retains identity")

			reject := func(
				name string,
				candidate Vault,
				secret []byte,
				h, expectedID string,
			) {
				t.Helper()

				recovered, err := RecoverIdentity(
					candidate, secret, h, expectedID,
				)

				if err == nil {
					recovered.Destroy()
					t.Fatal(name + " accepted")
				}

				t.Log("PASS: " + name + " rejected")
			}

			wrong, err := GenerateRecoveryKey()
			if err != nil {
				t.Fatal(err)
			}
			defer clear(wrong)

			reject(
				"Wrong recovery key",
				loaded, wrong, holder, id,
			)

			reject(
				"Wrong holder",
				loaded, recovery, "node:other", id,
			)

			reject(
				"Wrong identity fingerprint",
				loaded, recovery, holder, "sha384:wrong",
			)

			encoded, err := json.Marshal(loaded)
			if err != nil {
				t.Fatal(err)
			}

			mutations := []struct {
				name   string
				change func(*Vault)
			}{
				{
					"Ciphertext tampering",
					func(v *Vault) {
						v.Ciphertext[0] ^= 1
					},
				},
				{
					"Nonce tampering",
					func(v *Vault) {
						v.Nonce[0] ^= 1
					},
				},
				{
					"Suite downgrade",
					func(v *Vault) {
						v.Suite = "unsafe"
					},
				},
				{
					"Version downgrade",
					func(v *Vault) {
						v.Version = 0
					},
				},
				{
					"Truncated vault",
					func(v *Vault) {
						v.Ciphertext = v.Ciphertext[:8]
					},
				},
			}

			for _, mutation := range mutations {
				var modified Vault

				if err := json.Unmarshal(
					encoded, &modified,
				); err != nil {
					t.Fatal(err)
				}

				mutation.change(&modified)

				reject(
					mutation.name,
					modified, recovery, holder, id,
				)
			}

			replacement, err := GenerateRecoveryKey()
			if err != nil {
				t.Fatal(err)
			}
			defer clear(replacement)

			rotated, err := ProtectIdentity(
				restored, replacement,
			)
			if err != nil {
				t.Fatal(err)
			}

			reject(
				"Old recovery key against new vault",
				rotated, recovery, holder, id,
			)

			rotatedPath := filepath.Join(
				dir, "identity-rotated.vault",
			)

			if err := SaveVault(
				rotatedPath, rotated,
			); err != nil {
				t.Fatal(err)
			}

			rotatedLoaded, err := LoadVault(rotatedPath)
			if err != nil {
				t.Fatal(err)
			}

			recovered, err := RecoverIdentity(
				rotatedLoaded, replacement, holder, id,
			)
			if err != nil {
				t.Fatal(err)
			}
			recovered.Destroy()

			t.Log("PASS: Recovery-key rotation")

			if err := os.Chmod(
				vaultPath, 0644,
			); err != nil {
				t.Fatal(err)
			}

			if _, err := LoadVault(vaultPath); err == nil {
				t.Fatal("unsafe permissions accepted")
			}

			t.Log("PASS: Unsafe permissions rejected")
		})
	}
}
