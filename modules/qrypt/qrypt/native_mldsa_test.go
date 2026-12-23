package qrypt

import (
	"crypto/mldsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeMLDSA(t *testing.T) {
	for _, params := range []mldsa.Parameters{mldsa.MLDSA65(), mldsa.MLDSA87()} {
		t.Run(params.String(), func(t *testing.T) {
			t.Setenv("PATH", "")
			sk, err := mldsa.GenerateKey(params)
			if err != nil { t.Fatal(err) }
			priv, err := x509.MarshalPKCS8PrivateKey(sk)
			if err != nil { t.Fatal(err) }
			pub, err := x509.MarshalPKIXPublicKey(sk.PublicKey())
			if err != nil { t.Fatal(err) }
			dir := t.TempDir()
			privatePath := filepath.Join(dir, "private.pem")
			publicPath := filepath.Join(dir, "public.pem")
			if err := os.WriteFile(privatePath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}), 0600); err != nil { t.Fatal(err) }
			if err := os.WriteFile(publicPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}), 0600); err != nil { t.Fatal(err) }
			msg := []byte("native acceptance")
			suite := params.String()
			sig, err := Sign(privatePath, suite, "test.native", msg)
			if err != nil { t.Fatal(err) }
			if len(sig.Value) != params.SignatureSize() { t.Fatal("unexpected signature size") }
			if err := Verify(publicPath, suite, "test.native", msg, sig); err != nil { t.Fatal(err) }
			if Verify(publicPath, suite, "test.native", []byte("modified"), sig) == nil { t.Fatal("modified message accepted") }
			if Verify(publicPath, suite, "other", msg, sig) == nil { t.Fatal("wrong context accepted") }
			wrong := "ML-DSA-65"
			if suite == wrong { wrong = "ML-DSA-87" }
			if _, err := Sign(privatePath, wrong, "test.native", msg); err == nil { t.Fatal("wrong key suite accepted") }
			sig.Value[0] ^= 1
			if Verify(publicPath, suite, "test.native", msg, sig) == nil { t.Fatal("tampered signature accepted") }
			if err := os.WriteFile(privatePath, []byte("invalid PEM"), 0600); err != nil { t.Fatal(err) }
			if _, err := Sign(privatePath, suite, "test.native", msg); err == nil { t.Fatal("malformed key accepted") }
		})
	}
}
