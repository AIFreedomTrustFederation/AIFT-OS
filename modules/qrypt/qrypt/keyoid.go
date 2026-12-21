package qrypt

import (
	"encoding/asn1"
	"errors"
)

type algorithmIdentifier struct {
	Algorithm  asn1.ObjectIdentifier
	Parameters asn1.RawValue `asn1:"optional"`
}

type publicKeyInfo struct {
	Algorithm algorithmIdentifier
	PublicKey asn1.BitString
}

func checkPublicKeyOID(
	der []byte, suite string,
) error {

	expected := map[string]string{
		"ML-DSA-65":         "2.16.840.1.101.3.4.3.18",
		"ML-DSA-87":         "2.16.840.1.101.3.4.3.19",
		"SLH-DSA-SHA2-256s": "2.16.840.1.101.3.4.3.24",
	}

	var key publicKeyInfo

	rest, err := asn1.Unmarshal(der, &key)

	if err != nil || len(rest) != 0 {
		return errors.New("invalid public key encoding")
	}

	oid, ok := expected[suite]

	if !ok || key.Algorithm.Algorithm.String() != oid {
		return errors.New("key algorithm mismatch")
	}

	return nil
}
