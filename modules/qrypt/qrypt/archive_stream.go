package qrypt

import (
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type ArchiveChunkSink func(
	address string,
	object SignedObject,
) error

func ArchiveChunkContext(
	context, archiveID string,
	index int,
) string {
	return fmt.Sprintf(
		"%s/archive/%s/chunk/%d",
		context, archiveID, index,
	)
}

func SealArchive(
	source io.Reader,
	recipient *mlkem.EncapsulationKey768,
	privateKey, signer, suite, context string,
	sink ArchiveChunkSink,
) (SignedArchiveManifest, error) {

	if source == nil || recipient == nil ||
		sink == nil || signer == "" ||
		len(signer) > 256 ||
		context == "" || len(context) > 2048 ||
		!allowedSuite(suite) {
		return SignedArchiveManifest{},
			errors.New("invalid archive parameters")
	}

	var randomID [32]byte

	if _, err := rand.Read(randomID[:]); err != nil {
		return SignedArchiveManifest{}, err
	}

	m := ArchiveManifest{
		Version:   ArchiveVersion,
		ArchiveID: hex.EncodeToString(randomID[:]),
		Signer:    signer,
		Context:   context,
		Chunks:    make([]ArchiveChunk, 0),
	}

	digest := sha512.New384()
	buffer := make([]byte, ArchiveChunkSize)
	defer clear(buffer)

	for {
		n, readErr := io.ReadFull(source, buffer)

		if readErr != nil &&
			readErr != io.EOF &&
			readErr != io.ErrUnexpectedEOF {
			return SignedArchiveManifest{}, readErr
		}

		if n == 0 {
			break
		}

		if len(m.Chunks) >= MaxArchiveChunks ||
			m.Size+int64(n) > MaxArchiveSize {
			return SignedArchiveManifest{},
				errors.New("archive exceeds limit")
		}

		index := len(m.Chunks)
		ctx := ArchiveChunkContext(
			context, m.ArchiveID, index,
		)

		digest.Write(buffer[:n])

		object, err := SealObject(
			recipient,
			privateKey,
			signer,
			suite,
			ctx,
			buffer[:n],
		)

		if err != nil {
			return SignedArchiveManifest{}, err
		}

		address, err := ContentAddress(object)
		if err != nil {
			return SignedArchiveManifest{}, err
		}

		if err := sink(address, object); err != nil {
			return SignedArchiveManifest{}, err
		}

		m.Chunks = append(m.Chunks, ArchiveChunk{
			Index:   index,
			Size:    n,
			Address: address,
		})

		m.Size += int64(n)
		clear(buffer[:n])

		if readErr == io.ErrUnexpectedEOF {
			break
		}
	}

	m.Digest = hex.EncodeToString(digest.Sum(nil))

	return SignArchiveManifest(
		m, privateKey, suite,
	)
}

func ArchiveManifestAddress(
	signed SignedArchiveManifest,
) (string, error) {
	if err := signed.Manifest.Validate(); err != nil {
		return "", err
	}

	data, err := json.Marshal(signed)
	if err != nil {
		return "", err
	}

	digest := sha512.Sum384(data)

	return "sha384:" +
		hex.EncodeToString(digest[:]), nil
}
