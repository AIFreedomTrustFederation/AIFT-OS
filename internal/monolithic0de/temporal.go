package monolithic0de

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// TemporalSkew bounds harmless client clock read error. A jump backwards by
// more than this is treated as clock manipulation, not elapsed time.
const TemporalSkew = 2 * time.Minute

var (
	ErrClockRollback = errors.New("monolithic0de: clock rollback or untrusted time")
	ErrRestricted    = errors.New("monolithic0de: issuer in restricted recovery")
)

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
func (s *Store) alignTemporalLocked(st *State) error {
	now := s.now()
	if a, err := readAnchor(s.anchorPath); err == nil {
		if a.MaxSeenAt.After(st.MaxSeenAt) {
			st.MaxSeenAt = a.MaxSeenAt
			st.Epoch = a.Epoch
		}
		if a.Restricted {
			st.Restricted = true
			st.RestrictedReason = a.RestrictedReason
		}
	}
	if st.Restricted {
		return ErrRestricted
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
		if !st.Restricted {
			return nil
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
