package modulectl

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type RemoveOptions struct {
	DeletePersistentData   bool
	AuthorizationOperation string
}

type RemovalRecord struct {
	Schema                string    `json:"schema"`
	ModuleID              string    `json:"module_id"`
	Version               string    `json:"version"`
	RemovedAt             time.Time `json:"removed_at"`
	PreservedData         string    `json:"preserved_data,omitempty"`
	DeletedPersistentData bool      `json:"deleted_persistent_data"`
	BackupsRetained       int       `json:"backups_retained"`
}

// Remove stops a supervised module, refuses removal while required
// dependents exist, separates software removal from persistent-data deletion,
// and preserves state/backups unless explicit remove-data authorization is
// supplied. It is idempotent for an interrupted removal.
func (m *Manager) Remove(opts RemoveOptions) (*State, error) {
	op := opts.AuthorizationOperation
	if strings.TrimSpace(op) == "" {
		op = "remove"
	}
	st, err := m.Inspect()
	if err != nil {
		return nil, err
	}
	if st.Revision == 0 && st.Phase != "removed" {
		return nil, fmt.Errorf("%w: run install before remove", ErrNotInstalled)
	}
	if ta, ok := m.Authorizer.(*TransactionAuthorizer); ok && opts.DeletePersistentData {
		lock, err := m.lockTransaction(ta.Grant.GrantID)
		if err != nil {
			return nil, err
		}
		defer unlockTransaction(lock)
	}
	if err := m.authorize(op, st); err != nil {
		return nil, err
	}
	if st.Phase == "removed" {
		return m.finishRemoval()
	}
	if opts.DeletePersistentData {
		if err := m.authorize("remove-data", st); err != nil {
			return nil, err
		}
	}
	dependents, err := m.dependents()
	if err != nil {
		return nil, err
	}
	if len(dependents) > 0 {
		return nil, fmt.Errorf("cannot remove %s: required by %s; remove dependents first", m.ID, strings.Join(dependents, ", "))
	}
	if st.Phase == "running" || st.Phase == "degraded" || st.Phase == "starting" {
		if _, err := m.Stop(); err != nil {
			return nil, fmt.Errorf("stop before removal: %w", err)
		}
	} else if st.Phase != "stopped" {
		if _, err := m.withState(op, false, func(st *State) error {
			st.Phase = "stopped"
			st.PID = 0
			return nil
		}); err != nil {
			return nil, err
		}
	}
	backup, _ := latestBackup(m.Root, m.ID)
	if _, err := m.withState(op, false, func(st *State) error {
		st.Phase = "removed"
		st.PID = 0
		st.Backup = backup
		st.LastError = "removed"
		return nil
	}); err != nil {
		return nil, err
	}
	if err := m.cleanupRemoval(opts.DeletePersistentData); err != nil {
		return nil, err
	}
	return m.Inspect()
}

func (m *Manager) dependents() ([]string, error) {
	entries, err := os.ReadDir(m.Root)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == m.ID || entry.Name() == ".lifecycle.lock" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.Root, entry.Name(), "spec.json"))
		if err != nil {
			continue
		}
		var spec Spec
		if err := json.Unmarshal(data, &spec); err != nil {
			continue
		}
		if _, ok := spec.Requires[m.ID]; ok {
			out = append(out, entry.Name())
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	// deterministic order for operator-facing errors
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

type removalRecordFile struct {
	Record RemovalRecord `json:"record"`
}

func (m *Manager) cleanupRemoval(deleteData bool) error {
	ts := time.Now().UTC().Format("20060102T150405.000000000Z")
	preserved := ""
	deleted := deleteData
	if deleteData {
		if err := os.RemoveAll(m.stateDir()); err != nil {
			return err
		}
	} else if info, err := os.Stat(m.stateDir()); err == nil && info.IsDir() {
		dest := filepath.Join(m.ModuleDir, "preserved", ts)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err := os.Rename(m.stateDir(), dest); err != nil {
			return err
		}
		preserved = dest
	}
	// Software removal is separate from persistent data. Remove the staged
	// executable/spec only after data handling has completed or been refused.
	_ = os.RemoveAll(m.installDir())
	_ = os.Remove(m.SpecPath)
	backups := 0
	if entries, err := os.ReadDir(filepath.Join(m.ModuleDir, "backups")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				backups++
			}
		}
	}
	record := RemovalRecord{
		Schema:                "aift.module.removal.v1",
		ModuleID:              m.ID,
		Version:               m.currentVersion(),
		RemovedAt:             time.Now().UTC().Truncate(time.Second),
		PreservedData:         preserved,
		DeletedPersistentData: deleted,
		BackupsRetained:       backups,
	}
	data, _ := json.MarshalIndent(record, "", "  ")
	if err := os.WriteFile(filepath.Join(m.ModuleDir, "removal.json"), append(data, '\n'), 0600); err != nil {
		return err
	}
	return nil
}

func (m *Manager) currentVersion() string {
	st, err := m.Inspect()
	if err != nil {
		return ""
	}
	return st.Version
}

func (m *Manager) finishRemoval() (*State, error) {
	st, err := m.Inspect()
	if err != nil {
		return nil, err
	}
	if st.Phase != "removed" {
		return st, nil
	}
	data, err := os.ReadFile(filepath.Join(m.ModuleDir, "removal.json"))
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		// Interrupted before the record: default to preserving data.
		if err := m.cleanupRemoval(false); err != nil {
			return nil, err
		}
		return m.Inspect()
	}
	var wrapped removalRecordFile
	if err := json.Unmarshal(data, &wrapped); err != nil {
		return nil, fmt.Errorf("parse removal record: %w", err)
	}
	if wrapped.Record.DeletedPersistentData {
		if err := m.authorize("remove-data", st); err != nil {
			return nil, err
		}
	}
	_ = os.RemoveAll(m.installDir())
	_ = os.Remove(m.SpecPath)
	if wrapped.Record.DeletedPersistentData {
		// The record evidences an authorized deletion; complete any partial
		// removal but never delete data that the record says was preserved.
		_ = os.RemoveAll(m.stateDir())
	}
	return m.Inspect()
}
