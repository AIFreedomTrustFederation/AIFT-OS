package qrypt

import (
	"bytes"
	"context"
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
