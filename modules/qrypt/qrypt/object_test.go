package qrypt

import (
	"bytes"
	"crypto/mlkem"
	"encoding/json"
	"testing"
)

func TestSignedObjects(t *testing.T) {

	suites := []string{
		"ML-DSA-65",
		"ML-DSA-87",
		"SLH-DSA-SHA2-256s",
	}

	for _, suite := range suites {
		t.Run(suite, func(t *testing.T) {

			private, public := testKeys(t, suite)
			_, wrongPublic := testKeys(t, suite)

			key, err := mlkem.GenerateKey768()
			if err != nil {
				t.Fatal(err)
			}

			const signer = "agent:test"
			const domain = "tenant:test/object:001"

			message := []byte(
				"Federation signed storage object",
			)

			object, err := SealObject(
				key.EncapsulationKey(),
				private,
				signer,
				suite,
				domain,
				message,
			)

			if err != nil {
				t.Fatal(err)
			}

			address, err := ContentAddress(object)
			if err != nil {
				t.Fatal(err)
			}

			open := func(
				candidate SignedObject,
				pub, identity, algorithm,
				ctx, digest string,
			) ([]byte, error) {

				return OpenObject(
					key, candidate, pub,
					identity, algorithm,
					ctx, digest,
				)
			}

			restored, err := open(
				object, public, signer,
				suite, domain, address,
			)

			if err != nil ||
				!bytes.Equal(message, restored) {
				t.Fatal("object recovery failed", err)
			}

			t.Log("PASS: Signed object round trip")

			encoded, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}

			var decoded SignedObject

			if err := json.Unmarshal(
				encoded, &decoded,
			); err != nil {
				t.Fatal(err)
			}

			if _, err := open(
				decoded, public, signer,
				suite, domain, address,
			); err != nil {
				t.Fatal("serialization failed", err)
			}

			t.Log("PASS: Serialized object recovery")

			reject := func(
				name string,
				candidate SignedObject,
				pub, identity, algorithm,
				ctx, digest string,
			) {
				t.Helper()

				if _, err := open(
					candidate, pub, identity,
					algorithm, ctx, digest,
				); err == nil {
					t.Fatal(name + " accepted")
				}

				t.Log("PASS: " + name + " rejected")
			}

			reject(
				"Wrong signer key",
				object, wrongPublic, signer,
				suite, domain, address,
			)

			reject(
				"Wrong signer identity",
				object, public, "agent:other",
				suite, domain, address,
			)

			reject(
				"Wrong tenant context",
				object, public, signer,
				suite, "tenant:other", address,
			)

			reject(
				"Wrong content address",
				object, public, signer,
				suite, domain, "sha384:invalid",
			)

			reject(
				"Classical signature downgrade",
				object, public, signer,
				"Ed25519", domain, address,
			)

			wrongKey, err := mlkem.GenerateKey768()
			if err != nil {
				t.Fatal(err)
			}

			if _, err := OpenObject(
				wrongKey, object, public,
				signer, suite, domain, address,
			); err == nil {
				t.Fatal("wrong recipient accepted")
			}

			t.Log("PASS: Wrong recipient rejected")

			mutations := []struct {
				name   string
				change func(*SignedObject)
			}{
				{
					"Ciphertext substitution",
					func(o *SignedObject) {
						o.Body.Ciphertext[0] ^= 1
					},
				},
				{
					"Signature substitution",
					func(o *SignedObject) {
						o.Proof.Value[0] ^= 1
					},
				},
				{
					"KEM substitution",
					func(o *SignedObject) {
						o.Body.KEM[0] ^= 1
					},
				},
				{
					"Nonce substitution",
					func(o *SignedObject) {
						o.Body.Nonce[0] ^= 1
					},
				},
				{
					"Signer substitution",
					func(o *SignedObject) {
						o.Signer = "agent:forged"
					},
				},
				{
					"Encryption downgrade",
					func(o *SignedObject) {
						o.Body.Suite = "classical"
					},
				},
				{
					"Object version downgrade",
					func(o *SignedObject) {
						o.Version = 0
					},
				},
			}

			for _, mutation := range mutations {

				var modified SignedObject

				if err := json.Unmarshal(
					encoded, &modified,
				); err != nil {
					t.Fatal(err)
				}

				mutation.change(&modified)

				newAddress, err :=
					ContentAddress(modified)

				if err != nil {
					t.Fatal(err)
				}

				reject(
					mutation.name,
					modified, public, signer,
					suite, domain, newAddress,
				)
			}
		})
	}
}
