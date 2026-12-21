package qrypt

import (
	"crypto/mlkem"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
)

const ObjectVersion = 1
const ObjectDomain = "aift.fractalhub.object.v1"
const MaxObjectSize = 8 * 1024 * 1024

type SignedObject struct {
	Version int       `json:"version"`
	Signer  string    `json:"signer"`
	Body    Envelope  `json:"body"`
	Proof   Signature `json:"proof"`
}

type objectPayload struct {
	Protocol string   `json:"protocol"`
	Version  int      `json:"version"`
	Signer   string   `json:"signer"`
	Body     Envelope `json:"body"`
}

func objectBytes(o SignedObject) ([]byte, error) {
	return json.Marshal(objectPayload{
		Protocol: ObjectDomain,
		Version:  o.Version,
		Signer:   o.Signer,
		Body:     o.Body,
	})
}

func ContentAddress(o SignedObject) (string, error) {
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}

	digest := sha512.Sum384(data)

	return "sha384:" +
		hex.EncodeToString(digest[:]), nil
}

func SealObject(
	recipient *mlkem.EncapsulationKey768,
	privateKey string,
	signer string,
	suite string,
	context string,
	plaintext []byte,
) (SignedObject, error) {

	if signer == "" || len(signer) > 256 {
		return SignedObject{},
			errors.New("invalid signer")
	}

	if len(context) > 4096 ||
		len(plaintext) > MaxObjectSize {
		return SignedObject{},
			errors.New("object exceeds limit")
	}

	envelope, err := Seal(
		recipient, plaintext, context,
	)
	if err != nil {
		return SignedObject{}, err
	}

	object := SignedObject{
		Version: ObjectVersion,
		Signer:  signer,
		Body:    envelope,
	}

	payload, err := objectBytes(object)
	if err != nil {
		return SignedObject{}, err
	}

	object.Proof, err = Sign(
		privateKey,
		suite,
		ObjectDomain,
		payload,
	)

	if err != nil {
		return SignedObject{}, err
	}

	return object, nil
}

func VerifyObject(
	object SignedObject,
	publicKey string,
	expectedSigner string,
	expectedSuite string,
	expectedContext string,
	expectedAddress string,
) error {

	if object.Version != ObjectVersion ||
		expectedSigner == "" ||
		object.Signer != expectedSigner {

		return errors.New("object identity mismatch")
	}

	if object.Body.Version != Version ||
		object.Body.Suite != Suite ||
		expectedContext == "" ||
		object.Body.Context != expectedContext {

		return errors.New("envelope policy mismatch")
	}

	if len(object.Signer) > 256 ||
		len(object.Body.Context) > 4096 ||
		len(object.Body.KEM) != 1088 ||
		len(object.Body.Nonce) != 12 ||
		len(object.Body.Ciphertext) < 16 ||
		len(object.Body.Ciphertext) >
			MaxObjectSize+16 ||
		len(object.Proof.Value) > 65536 {

		return errors.New("invalid object size")
	}

	address, err := ContentAddress(object)
	if err != nil {
		return err
	}

	if expectedAddress == "" ||
		address != expectedAddress {

		return errors.New("content address mismatch")
	}

	payload, err := objectBytes(object)
	if err != nil {
		return err
	}

	return Verify(
		publicKey,
		expectedSuite,
		ObjectDomain,
		payload,
		object.Proof,
	)
}

func OpenObject(
	recipient *mlkem.DecapsulationKey768,
	object SignedObject,
	publicKey string,
	expectedSigner string,
	expectedSuite string,
	expectedContext string,
	expectedAddress string,
) ([]byte, error) {

	if err := VerifyObject(
		object,
		publicKey,
		expectedSigner,
		expectedSuite,
		expectedContext,
		expectedAddress,
	); err != nil {
		return nil, err
	}

	return Open(
		recipient,
		object.Body,
		expectedContext,
	)
}
