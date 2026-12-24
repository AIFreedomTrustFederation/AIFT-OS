package qrypt

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

const ArchiveVersion = 1
const ArchiveDomain = "aift.fractalhub.archive.v1"
const ArchiveChunkSize = 4 * 1024 * 1024
const MaxArchiveChunks = 16384
const MaxArchiveSize int64 = ArchiveChunkSize * MaxArchiveChunks

type ArchiveChunk struct {
	Index   int    `json:"index"`
	Size    int    `json:"size"`
	Address string `json:"address"`
}

type ArchiveManifest struct {
	Version   int            `json:"version"`
	ArchiveID string         `json:"archive_id"`
	Signer    string         `json:"signer"`
	Context   string         `json:"context"`
	Size      int64          `json:"size"`
	Digest    string         `json:"sha384"`
	Chunks    []ArchiveChunk `json:"chunks"`
}

type SignedArchiveManifest struct {
	Manifest ArchiveManifest `json:"manifest"`
	Proof    Signature       `json:"proof"`
}

func archiveHex(s string, size int) bool {
	if len(s) != size*2 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (m ArchiveManifest) Validate() error {
	if m.Version != ArchiveVersion ||
		!archiveHex(m.ArchiveID, 32) ||
		m.Signer == "" ||
		len(m.Signer) > 256 ||
		m.Context == "" ||
		len(m.Context) > 2048 ||
		m.Size < 0 ||
		m.Size > MaxArchiveSize ||
		!archiveHex(m.Digest, 48) ||
		len(m.Chunks) > MaxArchiveChunks {
		return errors.New("invalid archive manifest")
	}

	expected := (m.Size + ArchiveChunkSize - 1) /
		ArchiveChunkSize

	if int64(len(m.Chunks)) != expected {
		return errors.New("archive chunk count mismatch")
	}

	var total int64
	seen := make(map[string]bool)

	for i, c := range m.Chunks {
		if c.Index != i ||
			c.Size <= 0 ||
			c.Size > ArchiveChunkSize ||
			!strings.HasPrefix(c.Address, "sha384:") ||
			!archiveHex(strings.TrimPrefix(
				c.Address, "sha384:"), 48) ||
			seen[c.Address] {
			return errors.New("invalid archive chunk")
		}

		if i < len(m.Chunks)-1 &&
			c.Size != ArchiveChunkSize {
			return errors.New("invalid chunk boundary")
		}

		seen[c.Address] = true
		total += int64(c.Size)
	}

	if total != m.Size {
		return errors.New("archive size mismatch")
	}

	return nil
}

func SignArchiveManifest(
	m ArchiveManifest,
	privateKey, suite string,
) (SignedArchiveManifest, error) {
	if err := m.Validate(); err != nil {
		return SignedArchiveManifest{}, err
	}

	payload, err := json.Marshal(m)
	if err != nil {
		return SignedArchiveManifest{}, err
	}

	proof, err := Sign(
		privateKey, suite, ArchiveDomain, payload,
	)
	if err != nil {
		return SignedArchiveManifest{}, err
	}

	return SignedArchiveManifest{
		Manifest: m,
		Proof:    proof,
	}, nil
}

func VerifyArchiveManifest(
	signed SignedArchiveManifest,
	publicKey, suite, signer, context string,
) error {
	m := signed.Manifest

	if err := m.Validate(); err != nil {
		return err
	}

	if signer == "" || context == "" ||
		m.Signer != signer || m.Context != context {
		return errors.New("archive identity mismatch")
	}

	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}

	return Verify(
		publicKey, suite, ArchiveDomain,
		payload, signed.Proof,
	)
}
