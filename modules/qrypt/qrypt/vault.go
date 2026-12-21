package qrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const VaultVersion = 1
const VaultSuite = "AES-256-GCM"
const VaultDomain = "aift.qrypt.vault.v1"
const MaxVaultBytes = 1024 * 1024

type Identity struct {
	Version       int    `json:"version"`
	Holder        string `json:"holder"`
	KEMSeed       []byte `json:"kem_seed"`
	SignerPrivate []byte `json:"signer_private"`
	SignerPublic  []byte `json:"signer_public"`
	SignerSuite   string `json:"signer_suite"`
}

type Vault struct {
	Version    int    `json:"version"`
	Suite      string `json:"suite"`
	Holder     string `json:"holder"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

func GenerateRecoveryKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}

func (i *Identity) Destroy() {
	if i == nil {
		return
	}
	clear(i.KEMSeed)
	clear(i.SignerPrivate)
	i.KEMSeed = nil
	i.SignerPrivate = nil
}

func (i *Identity) EncryptionKey() (
	*mlkem.DecapsulationKey768, error,
) {
	if i == nil {
		return nil, errors.New("missing identity")
	}
	return mlkem.NewDecapsulationKey768(i.KEMSeed)
}

func (i *Identity) KeyID() (string, error) {
	key, err := i.EncryptionKey()
	if err != nil {
		return "", err
	}

	payload, err := json.Marshal(struct {
		Domain       string
		Holder       string
		KEMPublic    []byte
		SignerPublic []byte
		SignerSuite  string
	}{
		VaultDomain,
		i.Holder,
		key.EncapsulationKey().Bytes(),
		i.SignerPublic,
		i.SignerSuite,
	})

	if err != nil {
		return "", err
	}

	digest := sha512.Sum384(payload)
	return "sha384:" +
		hex.EncodeToString(digest[:]), nil
}

func NewIdentity(
	holder, suite string,
) (*Identity, error) {

	if holder == "" || len(holder) > 256 ||
		!allowedSuite(suite) {
		return nil, errors.New("invalid identity policy")
	}

	key, err := mlkem.GenerateKey768()
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "qrypt-identity-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	private := filepath.Join(dir, "private.pem")
	public := filepath.Join(dir, "public.pem")

	if err := openssl(
		"genpkey", "-algorithm", suite,
		"-out", private,
	); err != nil {
		return nil, err
	}

	if err := os.Chmod(private, 0600); err != nil {
		return nil, err
	}

	if err := openssl(
		"pkey", "-in", private,
		"-pubout", "-out", public,
	); err != nil {
		return nil, err
	}

	priv, err := os.ReadFile(private)
	if err != nil {
		return nil, err
	}

	pub, err := os.ReadFile(public)
	if err != nil {
		clear(priv)
		return nil, err
	}

	identity := &Identity{
		Version:       VaultVersion,
		Holder:        holder,
		KEMSeed:       key.Bytes(),
		SignerPrivate: priv,
		SignerPublic:  pub,
		SignerSuite:   suite,
	}

	if err := identity.Validate(); err != nil {
		identity.Destroy()
		return nil, err
	}

	return identity, nil
}

func (i *Identity) Validate() error {
	if i == nil ||
		i.Version != VaultVersion ||
		i.Holder == "" ||
		len(i.Holder) > 256 ||
		!allowedSuite(i.SignerSuite) ||
		len(i.SignerPrivate) == 0 ||
		len(i.SignerPrivate) > 65536 ||
		len(i.SignerPublic) == 0 ||
		len(i.SignerPublic) > 65536 {

		return errors.New("invalid identity")
	}

	if _, err := i.EncryptionKey(); err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "qrypt-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	private := filepath.Join(dir, "private.pem")
	public := filepath.Join(dir, "public.pem")
	derived := filepath.Join(dir, "derived.pem")

	if err := os.WriteFile(
		private, i.SignerPrivate, 0600,
	); err != nil {
		return err
	}

	if err := os.WriteFile(
		public, i.SignerPublic, 0600,
	); err != nil {
		return err
	}

	if err := checkKeySuite(
		private, i.SignerSuite, false,
	); err != nil {
		return err
	}

	if err := checkKeySuite(
		public, i.SignerSuite, true,
	); err != nil {
		return err
	}

	if err := openssl(
		"pkey", "-in", private,
		"-pubout", "-out", derived,
	); err != nil {
		return err
	}

	derivedPublic, err := os.ReadFile(derived)
	if err != nil {
		return err
	}

	if !bytes.Equal(derivedPublic, i.SignerPublic) {
		return errors.New("signer key pair mismatch")
	}

	return nil
}

func vaultCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New(
			"recovery key must contain 32 random bytes",
		)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	return cipher.NewGCM(block)
}

func vaultAAD(v Vault) ([]byte, error) {
	return json.Marshal(struct {
		Domain  string
		Version int
		Suite   string
		Holder  string
		Nonce   []byte
	}{
		VaultDomain,
		v.Version,
		v.Suite,
		v.Holder,
		v.Nonce,
	})
}

func ProtectIdentity(
	identity *Identity,
	recoveryKey []byte,
) (Vault, error) {

	if err := identity.Validate(); err != nil {
		return Vault{}, err
	}

	aead, err := vaultCipher(recoveryKey)
	if err != nil {
		return Vault{}, err
	}

	plain, err := json.Marshal(identity)
	if err != nil {
		return Vault{}, err
	}
	defer clear(plain)

	v := Vault{
		Version: VaultVersion,
		Suite:   VaultSuite,
		Holder:  identity.Holder,
		Nonce:   make([]byte, aead.NonceSize()),
	}

	if _, err := rand.Read(v.Nonce); err != nil {
		return Vault{}, err
	}

	aad, err := vaultAAD(v)
	if err != nil {
		return Vault{}, err
	}

	v.Ciphertext = aead.Seal(
		nil, v.Nonce, plain, aad,
	)

	return v, nil
}

func RecoverIdentity(
	v Vault,
	recoveryKey []byte,
	expectedHolder string,
	expectedKeyID string,
) (*Identity, error) {

	if v.Version != VaultVersion ||
		v.Suite != VaultSuite ||
		expectedHolder == "" ||
		expectedKeyID == "" ||
		v.Holder != expectedHolder ||
		len(v.Holder) > 256 ||
		len(v.Nonce) != 12 ||
		len(v.Ciphertext) < 16 ||
		len(v.Ciphertext) > MaxVaultBytes {

		return nil, errors.New("vault policy mismatch")
	}

	aead, err := vaultCipher(recoveryKey)
	if err != nil {
		return nil, err
	}

	aad, err := vaultAAD(v)
	if err != nil {
		return nil, err
	}

	plain, err := aead.Open(
		nil, v.Nonce, v.Ciphertext, aad,
	)
	if err != nil {
		return nil, errors.New("vault authentication failed")
	}
	defer clear(plain)

	var identity Identity

	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&identity); err != nil {
		identity.Destroy()
		return nil, err
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		identity.Destroy()
		return nil, errors.New("invalid identity encoding")
	}

	if identity.Holder != expectedHolder {
		identity.Destroy()
		return nil, errors.New("identity holder mismatch")
	}

	if err := identity.Validate(); err != nil {
		identity.Destroy()
		return nil, err
	}

	keyID, err := identity.KeyID()

	if err != nil || keyID != expectedKeyID {
		identity.Destroy()
		return nil, errors.New("identity key mismatch")
	}

	return &identity, nil
}

func SaveVault(path string, v Vault) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}

	if len(data) > MaxVaultBytes {
		return errors.New("vault exceeds limit")
	}

	dir := filepath.Dir(path)

	file, err := os.CreateTemp(dir, ".vault-")
	if err != nil {
		return err
	}

	temp := file.Name()
	defer os.Remove(temp)
	defer file.Close()

	if err := file.Chmod(0600); err != nil {
		return err
	}

	if _, err := file.Write(data); err != nil {
		return err
	}

	if err := file.Sync(); err != nil {
		return err
	}

	if err := file.Close(); err != nil {
		return err
	}

	// Atomic publication without replacing an
	// existing vault or following a destination link.
	if err := os.Link(temp, path); err != nil {
		return err
	}

	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()

	return directory.Sync()
}

func LoadVault(path string) (Vault, error) {
	var v Vault

	file, err := os.Open(path)
	if err != nil {
		return v, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return v, err
	}

	if !info.Mode().IsRegular() ||
		info.Mode().Perm()&0077 != 0 ||
		info.Size() > MaxVaultBytes {
		return v, errors.New("unsafe vault file")
	}

	data, err := io.ReadAll(
		io.LimitReader(file, MaxVaultBytes+1),
	)
	if err != nil {
		return v, err
	}

	if len(data) > MaxVaultBytes {
		return v, errors.New("vault exceeds limit")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&v); err != nil {
		return Vault{}, err
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		return Vault{}, errors.New("invalid vault encoding")
	}

	return v, nil
}
