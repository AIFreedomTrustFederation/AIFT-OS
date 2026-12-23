package qrypt

import (
	"bytes"
	"context"
 "crypto/mldsa"
 "crypto/x509"
 "encoding/pem"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type Signature struct {
	Version int    `json:"version"`
	Suite   string `json:"suite"`
	Context string `json:"context"`
	Value   []byte `json:"value"`
}

func allowedSuite(s string) bool {
	switch s {
	case "ML-DSA-65",
		"ML-DSA-87",
		"SLH-DSA-SHA2-256s":
		return true
	default:
		return false
	}
}

func signaturePayload(
	suite, domain string,
	message []byte,
) ([]byte, error) {

	if !allowedSuite(suite) || domain == "" {
		return nil, errors.New("invalid signature policy")
	}

	if len(message) > 16*1024*1024 {
		return nil, errors.New("message exceeds limit")
	}

	return json.Marshal(struct {
		Protocol string
		Version  int
		Suite    string
		Context  string
		Message  []byte
	}{
		"aift.qrypt.signature",
		1,
		suite,
		domain,
		message,
	})
}

func openssl(args ...string) error {
	ctx, cancel := context.WithTimeout(
		context.Background(), 60*time.Second,
	)
	defer cancel()

	cmd := exec.CommandContext(
		ctx, "/usr/bin/openssl", args...,
	)

	return cmd.Run()
}

func checkKeySuite(
	keyPath, suite string,
	public bool,
) error {

	if !allowedSuite(suite) {
		return errors.New("unsupported suite")
	}

	args := []string{"pkey", "-in", keyPath}

	if public {
		args = append(args, "-pubin")
	}

	args = append(args, "-pubout", "-outform", "DER")

	ctx, cancel := context.WithTimeout(
		context.Background(), 15*time.Second,
	)
	defer cancel()

	der, err := exec.CommandContext(
		ctx, "/usr/bin/openssl", args...,
	).Output()

	if err != nil {
		return err
	}

	return checkPublicKeyOID(der, suite)
}


// nativeMLDSAKey loads the existing PEM key format without invoking a subprocess.
func nativeMLDSAKey(path string, public bool) (any, error) {
 data, err := os.ReadFile(path)
 if err != nil { return nil, err }
 defer clear(data)
 block, rest := pem.Decode(data)
 if block == nil || len(bytes.TrimSpace(rest)) != 0 { return nil, errors.New("invalid PEM key") }
 defer clear(block.Bytes)
 if public {
  if block.Type != "PUBLIC KEY" { return nil, errors.New("invalid public key type") }
  return x509.ParsePKIXPublicKey(block.Bytes)
 }
 if block.Type != "PRIVATE KEY" { return nil, errors.New("invalid private key type") }
 return x509.ParsePKCS8PrivateKey(block.Bytes)
}
func nativeMLDSASuite(suite string) bool {
 return suite == "ML-DSA-65" || suite == "ML-DSA-87"
}

func Sign(
	privateKey, suite, domain string,
	message []byte,
) (Signature, error) {

	payload, err := signaturePayload(
		suite, domain, message,
	)
	if err != nil {
		return Signature{}, err
	}

 if nativeMLDSASuite(suite) {
  key, err := nativeMLDSAKey(privateKey, false)
  if err != nil { return Signature{}, err }
  sk, ok := key.(*mldsa.PrivateKey)
  if !ok || sk.PublicKey().Parameters().String() != suite { return Signature{}, errors.New("key suite mismatch") }
  value, err := sk.Sign(nil, payload, nil)
  if err != nil { return Signature{}, err }
  return Signature{Version: 1, Suite: suite, Context: domain, Value: value}, nil
 }
	if err := checkKeySuite(
		privateKey, suite, false,
	); err != nil {
		return Signature{}, err
	}

	dir, err := os.MkdirTemp("", "qrypt-sign-")
	if err != nil {
		return Signature{}, err
	}
	defer os.RemoveAll(dir)

	input := filepath.Join(dir, "payload")
	output := filepath.Join(dir, "signature")

	if err := os.WriteFile(
		input, payload, 0600,
	); err != nil {
		return Signature{}, err
	}

	if err := openssl(
		"pkeyutl", "-sign", "-rawin",
		"-inkey", privateKey,
		"-in", input,
		"-out", output,
	); err != nil {
		return Signature{}, err
	}

	value, err := os.ReadFile(output)
	if err != nil {
		return Signature{}, err
	}

	return Signature{
		Version: 1,
		Suite:   suite,
		Context: domain,
		Value:   value,
	}, nil
}

func Verify(
	publicKey, expectedSuite, expectedContext string,
	message []byte,
	signature Signature,
) error {

	if signature.Version != 1 ||
		signature.Suite != expectedSuite ||
		signature.Context != expectedContext ||
		!allowedSuite(expectedSuite) ||
		len(signature.Value) == 0 ||
		len(signature.Value) > 65536 {

		return errors.New("signature policy mismatch")
	}

 if nativeMLDSASuite(expectedSuite) {
  payload, err := signaturePayload(expectedSuite, expectedContext, message)
  if err != nil { return err }
  key, err := nativeMLDSAKey(publicKey, true)
  if err != nil { return err }
  pk, ok := key.(*mldsa.PublicKey)
  if !ok || pk.Parameters().String() != expectedSuite { return errors.New("key suite mismatch") }
  return mldsa.Verify(pk, payload, signature.Value, nil)
 }
	if err := checkKeySuite(
		publicKey, expectedSuite, true,
	); err != nil {
		return err
	}

	payload, err := signaturePayload(
		expectedSuite, expectedContext, message,
	)
	if err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "qrypt-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	input := filepath.Join(dir, "payload")
	sigfile := filepath.Join(dir, "signature")

	if err := os.WriteFile(
		input, payload, 0600,
	); err != nil {
		return err
	}

	if err := os.WriteFile(
		sigfile, signature.Value, 0600,
	); err != nil {
		return err
	}

	return openssl(
		"pkeyutl", "-verify", "-rawin",
		"-pubin", "-inkey", publicKey,
		"-in", input,
		"-sigfile", sigfile,
	)
}

func EqualSignatures(a, b Signature) bool {
	return a.Version == b.Version &&
		a.Suite == b.Suite &&
		a.Context == b.Context &&
		bytes.Equal(a.Value, b.Value)
}
