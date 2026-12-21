package qrypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha512"
	"encoding/json"
	"errors"
)

const Suite = "ML-KEM-768/HKDF-SHA384/AES-256-GCM"
const Version = 1

type Envelope struct {
	Version    int    `json:"version"`
	Suite      string `json:"suite"`
	Context    string `json:"context"`
	KEM        []byte `json:"kem"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

type header struct {
	Version int
	Suite   string
	Context string
	KEM     []byte
	Nonce   []byte
}

func aad(e Envelope) ([]byte, error) {
	return json.Marshal(header{
		Version: e.Version,
		Suite:   e.Suite,
		Context: e.Context,
		KEM:     e.KEM,
		Nonce:   e.Nonce,
	})
}

func newCipher(secret, metadata []byte) (cipher.AEAD, error) {
	digest := sha512.Sum384(metadata)

	key, err := hkdf.Key(
		sha512.New384,
		secret,
		digest[:],
		"aift.qrypt.envelope.v1",
		32,
	)

	if err != nil {
		return nil, err
	}

	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	return cipher.NewGCM(block)
}

func Seal(
	recipient *mlkem.EncapsulationKey768,
	plaintext []byte,
	context string,
) (Envelope, error) {

	if recipient == nil || context == "" {
		return Envelope{}, errors.New("invalid recipient or context")
	}

	secret, encapsulation := recipient.Encapsulate()
	defer clear(secret)

	e := Envelope{
		Version: Version,
		Suite:   Suite,
		Context: context,
		KEM:     encapsulation,
		Nonce:   make([]byte, 12),
	}

	if _, err := rand.Read(e.Nonce); err != nil {
		return Envelope{}, err
	}

	metadata, err := aad(e)
	if err != nil {
		return Envelope{}, err
	}

	aead, err := newCipher(secret, metadata)
	if err != nil {
		return Envelope{}, err
	}

	e.Ciphertext = aead.Seal(
		nil, e.Nonce, plaintext, metadata,
	)

	return e, nil
}

func Open(
	recipient *mlkem.DecapsulationKey768,
	e Envelope,
	expectedContext string,
) ([]byte, error) {

	if recipient == nil {
		return nil, errors.New("missing recipient")
	}

	if e.Version != Version || e.Suite != Suite {
		return nil, errors.New("unsupported envelope suite")
	}

	if expectedContext == "" || e.Context != expectedContext {
		return nil, errors.New("context mismatch")
	}

	if len(e.Nonce) != 12 || len(e.Ciphertext) < 16 {
		return nil, errors.New("invalid envelope")
	}

	secret, err := recipient.Decapsulate(e.KEM)
	if err != nil {
		return nil, err
	}

	defer clear(secret)

	metadata, err := aad(e)
	if err != nil {
		return nil, err
	}

	aead, err := newCipher(secret, metadata)
	if err != nil {
		return nil, err
	}

	return aead.Open(
		nil, e.Nonce, e.Ciphertext, metadata,
	)
}
