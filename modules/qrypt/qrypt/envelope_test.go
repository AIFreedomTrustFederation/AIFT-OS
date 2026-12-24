package qrypt

import (
	"bytes"
	"crypto/mlkem"
	"encoding/json"
	"testing"
)

func fixture(t *testing.T) (
	*mlkem.DecapsulationKey768,
	Envelope,
) {
	t.Helper()

	key, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}

	e, err := Seal(
		key.EncapsulationKey(),
		[]byte("FractalHub test object"),
		"tenant:test/object:001",
	)

	if err != nil {
		t.Fatal(err)
	}

	return key, e
}

func TestRoundTrip(t *testing.T) {
	key, e := fixture(t)

	data, err := Open(key, e, e.Context)

	if err != nil ||
		string(data) != "FractalHub test object" {
		t.Fatal("round trip failed", err)
	}
}

func TestSerialization(t *testing.T) {
	key, e := fixture(t)

	encoded, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}

	var restored Envelope

	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(key, restored, e.Context); err != nil {
		t.Fatal(err)
	}
}

func TestWrongKeyRejected(t *testing.T) {
	_, e := fixture(t)

	wrong, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Open(wrong, e, e.Context); err == nil {
		t.Fatal("wrong key accepted")
	}
}

func TestCiphertextTampering(t *testing.T) {
	key, e := fixture(t)
	e.Ciphertext[0] ^= 1

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("tampering accepted")
	}
}

func TestKEMTampering(t *testing.T) {
	key, e := fixture(t)
	e.KEM[0] ^= 1

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("modified encapsulation accepted")
	}
}

func TestContextMismatch(t *testing.T) {
	key, e := fixture(t)

	if _, err := Open(key, e, "tenant:other"); err == nil {
		t.Fatal("cross-context access accepted")
	}
}

func TestMetadataTampering(t *testing.T) {
	key, e := fixture(t)
	e.Context = "tenant:modified"

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("modified metadata accepted")
	}
}

func TestDowngradeRejected(t *testing.T) {
	key, e := fixture(t)
	e.Suite = "classical-only"

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("downgrade accepted")
	}
}

func TestVersionRejected(t *testing.T) {
	key, e := fixture(t)
	e.Version = 0

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("invalid version accepted")
	}
}

func TestNonceTampering(t *testing.T) {
	key, e := fixture(t)
	e.Nonce[0] ^= 1

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("modified nonce accepted")
	}
}

func TestIndependentEncryption(t *testing.T) {
	key, first := fixture(t)

	second, err := Seal(
		key.EncapsulationKey(),
		[]byte("FractalHub test object"),
		first.Context,
	)

	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(first.KEM, second.KEM) ||
		bytes.Equal(first.Ciphertext, second.Ciphertext) {
		t.Fatal("encryption randomness reused")
	}
}

func TestMalformedNonce(t *testing.T) {
	key, e := fixture(t)
	e.Nonce = []byte{1}

	if _, err := Open(key, e, e.Context); err == nil {
		t.Fatal("malformed nonce accepted")
	}
}
