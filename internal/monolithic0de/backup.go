package monolithic0de

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// BackupSchema identifies a verified Monolithic0de backup directory.
const BackupSchema = "aift.monolithic0de.backup.v1"

// ErrBackupInvalid is returned when a backup is incomplete, altered or does
// not open as a consistent store.
var ErrBackupInvalid = errors.New("monolithic0de: backup invalid")

// Backup file names. The witness is copied under its default name even when
// the live store keeps it at a separate path.
const (
	backupState    = "state.json"
	backupAnchor   = "temporal.json"
	backupWitness  = "temporal-witness.json"
	backupManifest = "manifest.json"
)

// BackupManifest describes one backup. It is written last, so a directory
// without a manifest is an incomplete backup.
type BackupManifest struct {
	Schema      string            `json:"schema"`
	CreatedAt   time.Time         `json:"createdAt"`
	MutationSeq int64             `json:"mutationSeq"`
	AuditSeq    int64             `json:"auditSeq"`
	AuditTip    string            `json:"auditTip"`
	Files       map[string]string `json:"files"` // name -> sha256 hex
}

// Backup writes a consistent copy of the authoritative state, the temporal
// anchor and the temporal witness into dest, which must not exist or be an
// empty directory. The copy is taken under the store lock, so no mutation can
// interleave, and only from a store whose audit chain verifies.
//
// A backup is not a way around rollback protection: restoring an older state
// next to a live witness that has moved on is refused by the witness check
// (ErrTemporalWitnessAhead, or ErrTemporalWitnessMatch when the witness is one
// mutation ahead) and the store is left restricted. Restore by opening the
// backup's own copy in a new directory, after retiring the old one.
func (s *Store) Backup(dest string) (BackupManifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(); err != nil {
		return BackupManifest{}, err
	}
	defer s.unlock()

	if fi, err := os.Lstat(dest); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup destination %s is a symlink", dest)
	}
	if err := emptyOrMissingDir(dest); err != nil {
		return BackupManifest{}, err
	}
	stateRaw, err := os.ReadFile(s.statePath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup: read state: %w", err)
	}
	anchorRaw, err := os.ReadFile(s.anchorPath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup: read anchor: %w", err)
	}
	witnessRaw, err := os.ReadFile(s.witnessPath)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup: read witness: %w", err)
	}
	var st State
	if err := json.Unmarshal(stateRaw, &st); err != nil {
		return BackupManifest{}, fmt.Errorf("%w: state: %v", ErrCorrupt, err)
	}
	if err := verifyAuditState(&st); err != nil {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup refused, audit does not verify: %w", err)
	}
	if err := checkCommittedTriple(&st, anchorRaw, witnessRaw); err != nil {
		return BackupManifest{}, fmt.Errorf("monolithic0de: backup refused: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return BackupManifest{}, err
	}
	if err := os.Chmod(dest, 0o700); err != nil {
		return BackupManifest{}, err
	}
	files := map[string][]byte{backupState: stateRaw, backupAnchor: anchorRaw, backupWitness: witnessRaw}
	m := BackupManifest{
		Schema:      BackupSchema,
		CreatedAt:   s.now().UTC(),
		MutationSeq: st.MutationSeq,
		AuditSeq:    st.Seq,
		AuditTip:    st.Chain,
		Files:       map[string]string{},
	}
	for _, name := range []string{backupState, backupAnchor, backupWitness} {
		if err := writeSynced(filepath.Join(dest, name), files[name]); err != nil {
			return BackupManifest{}, err
		}
		m.Files[name] = sha256Hex(files[name])
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return BackupManifest{}, err
	}
	if err := writeSynced(filepath.Join(dest, backupManifest), append(raw, '\n')); err != nil {
		return BackupManifest{}, err
	}
	syncDir(dest)
	return m, nil
}

// VerifyBackup checks a backup directory without touching it: the manifest,
// every file hash, that the temporal witness and anchor attest exactly the
// copied state, and that a scratch copy opens as a store whose audit chain
// verifies and matches the manifest's sequence numbers and tip. The manifest
// is not keyed, so the witness is the integrity record that a re-hashed,
// edited state cannot satisfy.
func VerifyBackup(dir string, now func() time.Time) (BackupManifest, error) {
	var m BackupManifest
	if err := checkBackupEntries(dir); err != nil {
		return m, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, backupManifest))
	if err != nil {
		return m, fmt.Errorf("%w: manifest: %v", ErrBackupInvalid, err)
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.Schema != BackupSchema {
		return m, fmt.Errorf("%w: unsupported or unreadable manifest", ErrBackupInvalid)
	}
	if len(m.Files) != 3 {
		return m, fmt.Errorf("%w: manifest must list exactly three files", ErrBackupInvalid)
	}
	scratch, err := os.MkdirTemp("", "m0-verify-backup-")
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(scratch)
	data := map[string][]byte{}
	for _, name := range []string{backupState, backupAnchor, backupWitness} {
		want, ok := m.Files[name]
		if !ok {
			return m, fmt.Errorf("%w: manifest does not list %s", ErrBackupInvalid, name)
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return m, fmt.Errorf("%w: %s: %v", ErrBackupInvalid, name, err)
		}
		if sha256Hex(raw) != want {
			return m, fmt.Errorf("%w: %s does not match its manifest hash", ErrBackupInvalid, name)
		}
		if err := os.WriteFile(filepath.Join(scratch, name), raw, 0o600); err != nil {
			return m, err
		}
		data[name] = raw
	}
	var copied State
	if err := json.Unmarshal(data[backupState], &copied); err != nil {
		return m, fmt.Errorf("%w: state: %v", ErrBackupInvalid, err)
	}
	if err := checkCommittedTriple(&copied, data[backupAnchor], data[backupWitness]); err != nil {
		return m, fmt.Errorf("%w: %v", ErrBackupInvalid, err)
	}
	store, err := OpenWithOptions(scratch, now, OpenOptions{WitnessPath: filepath.Join(scratch, backupWitness), RequireWitness: true})
	if err != nil {
		return m, fmt.Errorf("%w: does not open: %v", ErrBackupInvalid, err)
	}
	if err := store.VerifyAudit(); err != nil {
		return m, fmt.Errorf("%w: audit: %v", ErrBackupInvalid, err)
	}
	st, err := store.readState()
	if err != nil {
		return m, fmt.Errorf("%w: %v", ErrBackupInvalid, err)
	}
	if st.MutationSeq != m.MutationSeq || st.Seq != m.AuditSeq || st.Chain != m.AuditTip {
		return m, fmt.Errorf("%w: state does not match manifest sequence or audit tip", ErrBackupInvalid)
	}
	if st.Restricted {
		return m, fmt.Errorf("%w: store is restricted (%s)", ErrBackupInvalid, st.RestrictedReason)
	}
	return m, nil
}

// checkCommittedTriple requires that the anchor and the witness attest
// exactly this state, the way a completed mutation leaves them: the witness
// carries the same mutation sequence, epoch, high-water mark and state hash,
// the anchor the same epoch and high-water mark, and neither the state nor
// the anchor is restricted. A witness behind the state (a crash between the
// state and witness commits) is also refused; the next successful mutation
// re-anchors it, after which a backup can be taken.
func checkCommittedTriple(st *State, anchorRaw, witnessRaw []byte) error {
	var w temporalWitness
	if err := json.Unmarshal(witnessRaw, &w); err != nil || w.Version != 1 {
		return errors.New("temporal witness is unreadable or has an unsupported version")
	}
	var a temporalAnchor
	if err := json.Unmarshal(anchorRaw, &a); err != nil {
		return errors.New("temporal anchor is unreadable")
	}
	if st.Restricted || a.Restricted {
		reason := st.RestrictedReason
		if reason == "" {
			reason = a.RestrictedReason
		}
		return fmt.Errorf("store is restricted (%s)", reason)
	}
	if w.Seq != st.MutationSeq {
		return fmt.Errorf("temporal witness attests mutation %d but state is at %d", w.Seq, st.MutationSeq)
	}
	if w.Epoch != st.Epoch || !w.MaxSeenAt.Equal(st.MaxSeenAt) {
		return errors.New("temporal witness epoch or high-water mark does not match state")
	}
	if a.Epoch != st.Epoch || !a.MaxSeenAt.Equal(st.MaxSeenAt) {
		return errors.New("temporal anchor epoch or high-water mark does not match state")
	}
	cp := *st
	if w.StateHash != stateHash(&cp) {
		return errors.New("state hash does not match temporal witness")
	}
	return nil
}

// checkBackupEntries refuses a backup directory holding anything but the
// manifest and the three data files as regular files. Symlinks, FIFOs and
// unexpected entries are rejected before any file is read.
func checkBackupEntries(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBackupInvalid, err)
	}
	allowed := map[string]bool{backupState: true, backupAnchor: true, backupWitness: true, backupManifest: true}
	for _, e := range entries {
		if !allowed[e.Name()] {
			return fmt.Errorf("%w: unexpected entry %s", ErrBackupInvalid, e.Name())
		}
		fi, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBackupInvalid, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a regular file", ErrBackupInvalid, e.Name())
		}
	}
	return nil
}

func emptyOrMissingDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("monolithic0de: backup destination %s is not empty", dir)
	}
	return nil
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
