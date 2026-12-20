package modulectl

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type RestoreOptions struct {
	Start              bool
	AuthorizeOperation string
}

type RecoverOptions struct {
	AllowCorruptRestore bool
	Start               bool
}

// Restore restores a verified backup into the module's disposable/current
// environment. It refuses active services unless it can stop them under the
// same authorization, restores software and state atomically enough to leave
// a recovering marker on interruption, and can optionally start the restored
// revision. Restoration is explicit and never inferred from a backup existing.
func (m *Manager) Restore(backupPath string, opts RestoreOptions) (ret *State, err error) {
	op := opts.AuthorizeOperation
	if strings.TrimSpace(op) == "" {
		op = "restore"
	}
	info, err := verifyBackup(backupPath)
	if err != nil {
		return nil, err
	}
	if info.ModuleID != m.ID {
		return nil, fmt.Errorf("backup module %q != manager %q", info.ModuleID, m.ID)
	}
	backupSpecData, err := os.ReadFile(filepath.Join(backupPath, "spec.json"))
	if err != nil {
		return nil, fmt.Errorf("backup spec missing: %w", err)
	}
	var backupSpec Spec
	if err := json.Unmarshal(backupSpecData, &backupSpec); err != nil {
		return nil, fmt.Errorf("parse backup spec: %w", err)
	}
	if backupSpec.ID != m.ID {
		return nil, fmt.Errorf("backup spec module %q != manager %q", backupSpec.ID, m.ID)
	}
	rm, err := New(backupSpec, m.Root, m.Authorizer)
	if err != nil {
		return nil, fmt.Errorf("restore spec invalid: %w", err)
	}
	if err := rm.checkDependencies(); err != nil {
		return nil, fmt.Errorf("restore dependency compatibility: %w", err)
	}
	st, err := m.Inspect()
	if err != nil {
		return nil, err
	}
	if st.Revision == 0 {
		return nil, fmt.Errorf("%w: restore requires an installed module", ErrNotInstalled)
	}
	var tx *transactionContext
	if ta, ok := m.Authorizer.(*TransactionAuthorizer); ok {
		if err := ta.AuthorizeRestore(st, info, backupSpec); err != nil {
			return nil, err
		}
		lock, err := m.lockTransaction(ta.Grant.GrantID)
		if err != nil {
			return nil, err
		}
		defer unlockTransaction(lock)
		txID := ta.Grant.GrantID + "-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		j, err := OpenModuleTransactionJournal(m.Root, st.ModuleID, txID)
		if err != nil {
			return nil, err
		}
		if err := j.Append(txID, "begin", map[string]string{"source": stateRevision(st), "target": specRevision(backupSpec), "grant": ta.Grant.GrantID}); err != nil {
			return nil, err
		}
		tx = &transactionContext{ta: ta, journal: j, txID: txID, source: stateRevision(st), target: specRevision(backupSpec)}
		if _, err := m.withStateTarget(op, specRevision(backupSpec), false, func(st *State) error {
			st.TransactionID = txID
			st.GrantID = ta.Grant.GrantID
			return nil
		}); err != nil {
			return nil, err
		}
	} else {
		if err := m.authorize(op, st); err != nil {
			return nil, err
		}
		if _, ok := m.Authorizer.(*ULPAuthorizer); ok {
			return nil, fmt.Errorf("%w: restoration requires a verified transaction grant", ErrUnauthorized)
		}
	}
	defer func() {
		if err == nil && ret != nil {
			if cerr := tx.commit(); cerr != nil && err == nil {
				err = cerr
			}
		} else if tx != nil {
			_ = tx.abort(fmt.Sprint(err))
		}
	}()
	if st.Phase == "running" || st.Phase == "degraded" || st.Phase == "starting" {
		if _, err := m.Stop(); err != nil {
			return nil, fmt.Errorf("stop before restore: %w", err)
		}
	} else if st.Phase == "failed" {
		if _, err := m.withStateTarget(op, specRevision(backupSpec), false, func(st *State) error {
			st.Phase = "stopped"
			st.PID = 0
			st.LastError = ""
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if _, err := m.withStateTarget(op, specRevision(backupSpec), false, func(st *State) error {
		st.Phase = "recovering"
		st.Backup = backupPath
		st.PID = 0
		st.LastError = "restoring"
		return nil
	}); err != nil {
		return nil, err
	}
	if _, err := restoreBackup(m.ModuleDir, backupPath, m.stateDir()); err != nil {
		return nil, fmt.Errorf("restore files: %w", err)
	}
	if _, err := m.withStateTarget(op, specRevision(backupSpec), false, func(st *State) error {
		st.Version = info.Version
		st.Digest = backupSpec.Digest
		st.Binary = filepath.Join(m.installDir(), "bin", filepath.Base(st.Binary))
		st.ConfigPath = filepath.Join(m.installDir(), "config.json")
		st.StateDir = m.stateDir()
		st.Phase = "stopped"
		st.PID = 0
		st.Backup = backupPath
		st.LastError = "restored"
		return nil
	}); err != nil {
		return nil, err
	}
	if !opts.Start {
		ret, err = m.Inspect()
		return ret, err
	}
	if _, err := rm.Start(); err != nil {
		return nil, fmt.Errorf("start restored revision: %w", err)
	}
	ret, err = rm.Inspect()
	return ret, err
}

// Recover resumes an interrupted restoration from the recorded backup, starts
// a failed revision when possible, or requires an explicit corrupt-state
// restore authorization. It never guesses a healthy state from a backup.
func (m *Manager) Recover(opts RecoverOptions) (*State, error) {
	st, err := m.Inspect()
	if err != nil {
		if !opts.AllowCorruptRestore {
			return nil, err
		}
		latest, err := latestBackup(m.Root, m.ID)
		if err != nil {
			return nil, fmt.Errorf("corrupt state and no usable backup: %w", err)
		}
		return m.Restore(latest, RestoreOptions{Start: opts.Start, AuthorizeOperation: "recover"})
	}
	if st.Backup != "" && (st.Phase == "recovering" || st.Phase == "failed") {
		if _, err := verifyBackup(st.Backup); err != nil {
			return nil, fmt.Errorf("recorded recovery backup invalid: %w", err)
		}
		return m.Restore(st.Backup, RestoreOptions{Start: opts.Start, AuthorizeOperation: "recover"})
	}
	if st.Phase == "failed" {
		if _, err := m.Start(); err == nil {
			return m.Inspect()
		}
		d, derr := m.Diagnose()
		if derr == nil && !d.OK {
			return nil, fmt.Errorf("module failed and could not start; diagnose manually: %w", derr)
		}
		return nil, fmt.Errorf("module failed; restore a backup or repair manually")
	}
	return m.Inspect()
}

func latestBackup(root, moduleID string) (string, error) {
	dir := filepath.Join(root, moduleID, "backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return "", fmt.Errorf("no backups for %s", moduleID)
	}
	return paths[len(paths)-1], nil
}
