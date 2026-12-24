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

// TemporalSkew bounds harmless client clock read error. A jump backwards by
// more than this is treated as clock manipulation, not elapsed time.
const TemporalSkew = 2 * time.Minute

var (
	ErrClockRollback = errors.New("monolithic0de: clock rollback or untrusted time")
	ErrRestricted    = errors.New("monolithic0de: issuer in restricted recovery")
	// ErrNotRestricted is returned by ResolveRecovery when neither the state
	// nor the temporal anchor is restricted. Nothing is written, so recovery
	// cannot re-anchor the witness to a state that was never checked.
	ErrNotRestricted        = errors.New("monolithic0de: store is not in restricted recovery")
	ErrWitnessUnavailable   = errors.New("monolithic0de: temporal witness unavailable")
	ErrTemporalWitnessAhead = errors.New("monolithic0de: temporal witness is ahead of state")
	ErrTemporalWitnessMatch = errors.New("monolithic0de: state does not match temporal witness")
	// ErrStateMissing means the state file is gone while the anchor or witness
	// shows the store already had history. Re-initializing would erase the audit
	// log and restart scope fencing, so Open refuses instead.
	ErrStateMissing = errors.New("monolithic0de: state missing but store has recorded history")
)

type temporalWitness struct {
	Version   int       `json:"version"`
	MaxSeenAt time.Time `json:"maxSeenAt"`
	Epoch     int64     `json:"epoch"`
	Seq       int64     `json:"seq"`
	StateHash string    `json:"stateHash"`
	// HashFormat marks a witness whose StateHash is comparable with
	// stateHash of the state as read back from disk. Witnesses written before
	// the field existed carry 0 and are not hash-compared, so a store created
	// by an older build is re-anchored by its next mutation instead of being
	// restricted by an encoding difference.
	HashFormat int       `json:"hashFormat,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// witnessHashFormat is the current HashFormat.
const witnessHashFormat = 1

func readWitness(path string) (temporalWitness, error) {
	var w temporalWitness
	data, err := os.ReadFile(path)
	if err != nil {
		return w, err
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return w, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if w.Version != 1 {
		return w, fmt.Errorf("%w: unsupported witness version %d", ErrCorrupt, w.Version)
	}
	return w, nil
}

func (s *Store) writeWitness(st *State) error {
	if err := os.MkdirAll(filepath.Dir(s.witnessPath), 0700); err != nil {
		return err
	}
	w := temporalWitness{
		Version:    1,
		MaxSeenAt:  st.MaxSeenAt,
		Epoch:      st.Epoch,
		Seq:        st.MutationSeq,
		StateHash:  stateHash(st),
		HashFormat: witnessHashFormat,
		UpdatedAt:  s.now(),
	}
	data, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", s.witnessPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.witnessPath); err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(s.witnessPath)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (s *Store) writeWitnessIfNotAhead(st *State) error {
	w, err := readWitness(s.witnessPath)
	if err == nil && (w.MaxSeenAt.After(st.MaxSeenAt) || w.Epoch > st.Epoch) {
		return nil
	}
	return s.writeWitness(st)
}

func stateHash(st *State) string {
	st.Version = StateVersion
	data, err := json.Marshal(st)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkWitnessLocked compares the independent witness with the state as it
// was read from disk, before this mutation incremented MutationSeq:
// persistedSeq and persistedHash describe that on-disk state. A witness ahead
// of it means the state/anchor may have been rolled back; a witness at the
// same sequence whose state hash differs means the state was altered. Either
// way the store enters restricted recovery instead of trusting the state. A
// state ahead of the witness is treated as a crash between state and witness
// commit and is re-anchored by the next successful mutation.
func (s *Store) checkWitnessLocked(st *State, persistedSeq int64, persistedHash string) error {
	if s.initializing {
		return nil
	}
	w, err := readWitness(s.witnessPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !s.requireWitness {
			return nil
		}
		st.Restricted = true
		st.RestrictedReason = "temporal_witness_unavailable"
		st.Epoch++
		s.auditLocked(st, s.now(), "temporal_restrict", nil, "witness_unavailable", err.Error())
		return fmt.Errorf("%w: %v", ErrWitnessUnavailable, err)
	}
	if w.Seq > persistedSeq || w.MaxSeenAt.After(st.MaxSeenAt) || w.Epoch > st.Epoch {
		st.Restricted = true
		st.RestrictedReason = "temporal_witness_ahead"
		st.Epoch++
		s.auditLocked(st, s.now(), "temporal_restrict", nil, "witness_ahead",
			"witness_seq="+fmt.Sprintf("%d", w.Seq)+" state_seq="+fmt.Sprintf("%d", persistedSeq))
		return fmt.Errorf("%w: witness is ahead of state", ErrTemporalWitnessAhead)
	}
	if w.Seq == persistedSeq {
		if w.HashFormat == witnessHashFormat && w.StateHash != persistedHash {
			st.Restricted = true
			st.RestrictedReason = "temporal_witness_mismatch"
			st.Epoch++
			s.auditLocked(st, s.now(), "temporal_restrict", nil, "witness_mismatch", "state_hash_mismatch")
			return fmt.Errorf("%w: state hash does not match witness", ErrTemporalWitnessMatch)
		}
		return nil
	}
	// Witness is behind: the state is ahead (crash between state and witness
	// commit). Allow and re-anchor on the next successful mutation.
	return nil
}

type temporalAnchor struct {
	MaxSeenAt        time.Time `json:"maxSeenAt"`
	Epoch            int64     `json:"epoch"`
	Restricted       bool      `json:"restricted"`
	RestrictedReason string    `json:"restrictedReason,omitempty"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// alignTemporalLocked enforces the durable high-water mark before any state
// transition. It must run under the store lock. A backwards jump beyond the
// skew enters restricted recovery, revokes every active lease and increments
// the authority epoch. Expired and revoked leases are terminal: they are never
// moved back to active.
func (s *Store) alignTemporalLocked(st *State, persistedSeq int64, persistedHash string) error {
	now := s.now()
	a, err := readAnchor(s.anchorPath)
	switch {
	case err == nil:
		if a.MaxSeenAt.After(st.MaxSeenAt) {
			st.MaxSeenAt = a.MaxSeenAt
			st.Epoch = a.Epoch
		}
		if a.Restricted {
			st.Restricted = true
			st.RestrictedReason = a.RestrictedReason
		}
	case errors.Is(err, os.ErrNotExist):
		// A new store has no anchor until its first commit; the witness check
		// below still guards an existing store whose anchor was removed.
	case !s.initializing && !st.Restricted:
		// An anchor that exists but cannot be read may hide a higher
		// high-water mark or a restricted flag, so fail closed. The mutation's
		// error path then rewrites the anchor with the restricted state, and
		// ResolveRecovery is the operator's way back.
		st.Restricted = true
		st.RestrictedReason = "temporal_anchor_unreadable"
		st.Epoch++
		s.auditLocked(st, now, "temporal_restrict", nil, "anchor_unreadable", err.Error())
		return fmt.Errorf("%w: temporal anchor unreadable: %v", ErrRestricted, err)
	}
	if st.Restricted {
		return ErrRestricted
	}
	if err := s.checkWitnessLocked(st, persistedSeq, persistedHash); err != nil {
		return err
	}
	if st.MaxSeenAt.IsZero() {
		st.MaxSeenAt = now
	}
	if now.Before(st.MaxSeenAt.Add(-TemporalSkew)) {
		st.Restricted = true
		st.RestrictedReason = "clock_rollback"
		st.Epoch++
		for _, l := range st.Leases {
			if l.State == "active" {
				l.State = "revoked"
				l.Reason = "clock_rollback"
				l.Epoch = st.Epoch
				l.UpdatedAt = now
			}
		}
		s.auditLocked(st, now, "temporal_restrict", nil, "clock_rollback",
			"max_seen_at="+st.MaxSeenAt.Format(time.RFC3339Nano))
		return ErrClockRollback
	}
	if now.After(st.MaxSeenAt) {
		st.MaxSeenAt = now
	}
	return nil
}

func (s *Store) writeAnchor(st *State) error {
	a := temporalAnchor{
		MaxSeenAt:        st.MaxSeenAt,
		Epoch:            st.Epoch,
		Restricted:       st.Restricted,
		RestrictedReason: st.RestrictedReason,
		UpdatedAt:        s.now(),
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", s.anchorPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.anchorPath); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func readAnchor(path string) (temporalAnchor, error) {
	var a temporalAnchor
	data, err := os.ReadFile(path)
	if err != nil {
		return a, err
	}
	err = json.Unmarshal(data, &a)
	return a, err
}

// ResolveRecovery is an operator action after an explicit clock correction or
// other trusted-time restoration. It clears the restricted flag and re-anchors
// the high-water mark but never reactivates expired or revoked leases.
func (s *Store) ResolveRecovery(ack bool) error {
	return s.mutateRaw(func(st *State) error {
		// The anchor can carry the restriction when the state does not (for
		// example after a crash between the two writes), and an unreadable
		// anchor is itself a reason to be restricted.
		if a, err := readAnchor(s.anchorPath); err == nil {
			if a.Restricted && !st.Restricted {
				st.Restricted = true
				st.RestrictedReason = a.RestrictedReason
			}
		} else if !errors.Is(err, os.ErrNotExist) && !st.Restricted {
			st.Restricted = true
			st.RestrictedReason = "temporal_anchor_unreadable"
		}
		if !st.Restricted {
			return ErrNotRestricted
		}
		if !ack {
			return fmt.Errorf("%w: recovery acknowledgement required", ErrRestricted)
		}
		st.Restricted = false
		st.RestrictedReason = ""
		if now := s.now(); now.After(st.MaxSeenAt) {
			st.MaxSeenAt = now
		}
		s.auditLocked(st, s.now(), "temporal_resume", nil, "recovered", "operator acknowledged clock correction")
		return nil
	})
}
