package modulectl

import (
	"fmt"
	"path/filepath"
)

type UpgradeOptions struct {
	// RollbackOnFailure restores the verified pre-upgrade backup when the
	// staged version fails post-upgrade health. Set false for an explicit
	// recovery workflow; the failed revision is then left failed and must be
	// recovered under authorization.
	RollbackOnFailure bool
}

// Upgrade stages a new exact revision, backs up the current verified state,
// stops the old process, switches and starts the new revision, and verifies
// health. On post-start failure it restores the backup unless rollback is
// explicitly disabled. A lifecycle lock and ULP authorization apply at every
// mutation boundary; the backup is not a substitute for a lease.
func (m *Manager) Upgrade(newSpec Spec, opts UpgradeOptions) (ret *State, err error) {
	if newSpec.ID != m.ID {
		return nil, fmt.Errorf("upgrade target id %q != current %q", newSpec.ID, m.ID)
	}
	if newSpec.Schema != Schema {
		return nil, fmt.Errorf("%w: upgrade target schema %q", ErrUnsupportedSchema, newSpec.Schema)
	}
	if newSpec.Version == m.Spec.Version {
		st, err := m.Inspect()
		if err != nil {
			return nil, err
		}
		return st, nil
	}
	nm, err := New(newSpec, m.Root, m.Authorizer)
	if err != nil {
		return nil, err
	}
	if err := nm.checkDependencies(); err != nil {
		return nil, fmt.Errorf("upgrade dependency admission: %w", err)
	}
	st, err := m.Inspect()
	if err != nil {
		return nil, err
	}
	if st.Revision == 0 {
		return nil, fmt.Errorf("%w: run install before upgrade", ErrNotInstalled)
	}
	if st.Phase == "removed" {
		return nil, fmt.Errorf("module is removed; reinstall before upgrade")
	}
	if st.Version == newSpec.Version {
		return st, nil
	}
	var tx *transactionContext
	if ta, ok := m.Authorizer.(*TransactionAuthorizer); ok {
		if err := ta.AuthorizeUpgrade(st, newSpec); err != nil {
			return nil, err
		}
		lock, err := m.lockTransaction(ta.Grant.GrantID)
		if err != nil {
			return nil, err
		}
		defer unlockTransaction(lock)
		tx, err = beginUpgradeTransaction(m, st, newSpec)
		if err != nil {
			return nil, err
		}
	} else {
		if err := m.authorize("upgrade", st); err != nil {
			return nil, err
		}
		// A single-revision ULP lease cannot authorize the full transaction.
		if _, ok := m.Authorizer.(*ULPAuthorizer); ok {
			return nil, fmt.Errorf("%w: upgrade requires a verified transaction grant", ErrUnauthorized)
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
	active := st.Phase == "running" || st.Phase == "degraded" || st.Phase == "starting"
	if active {
		if err := m.health(); err != nil {
			return nil, fmt.Errorf("pre-upgrade health failed: %w", err)
		}
	}
	backup, err := m.createBackup("pre-upgrade")
	if err != nil {
		return nil, fmt.Errorf("pre-upgrade backup: %w", err)
	}
	stopOld := active
	if stopOld {
		if _, err := m.Stop(); err != nil {
			return nil, fmt.Errorf("stop old before upgrade: %w", err)
		}
	}
	binPath, err := nm.materialize()
	if err != nil {
		return nil, fmt.Errorf("stage new revision: %w", err)
	}
	if _, err := nm.withStateTarget("upgrade", specRevision(newSpec), false, func(st *State) error {
		st.Version = newSpec.Version
		st.Digest = newSpec.Digest
		st.Binary = binPath
		st.StateDir = nm.stateDir()
		st.ConfigPath = filepath.Join(m.installDir(), "config.json")
		st.Phase = "stopped"
		st.PID = 0
		st.LastError = ""
		return nil
	}); err != nil {
		if opts.RollbackOnFailure {
			if rbErr := m.rollbackBackup(backup.Path, stopOld, backup); rbErr != nil {
				return nil, fmt.Errorf("stage new revision: %v; rollback failed: %w", err, rbErr)
			}
		}
		return nil, err
	}
	if _, err := nm.Start(); err != nil {
		if opts.RollbackOnFailure {
			if rbErr := m.rollbackBackup(backup.Path, stopOld, backup); rbErr != nil {
				return nil, fmt.Errorf("start new revision failed: %v; rollback failed: %w", err, rbErr)
			}
		}
		return nil, err
	}
	ret, err = nm.Inspect()
	return ret, err
}

func (m *Manager) rollbackBackup(backupPath string, wasRunning bool, backup *BackupInfo) error {
	st, err := m.Inspect()
	if err != nil {
		return err
	}
	if st.Phase == "running" || st.Phase == "degraded" || st.Phase == "starting" {
		if _, err := m.Stop(); err != nil {
			return err
		}
	}
	if _, err := restoreBackup(m.ModuleDir, backupPath, m.stateDir()); err != nil {
		return err
	}
	old, err := m.readState()
	if err != nil {
		return err
	}
	if ta, ok := m.Authorizer.(*TransactionAuthorizer); ok {
		if err := ta.AuthorizeRollback(st, &old, backupPath); err != nil {
			return err
		}
	}
	if _, err := m.withStateTarget("rollback", stateRevision(&old), false, func(st *State) error {
		st.Version = old.Version
		st.Digest = old.Digest
		st.Binary = old.Binary
		st.ConfigPath = old.ConfigPath
		st.StateDir = m.stateDir()
		st.Phase = "stopped"
		st.PID = 0
		st.LastError = "rolled back from failed upgrade"
		return nil
	}); err != nil {
		return err
	}
	if wasRunning {
		if _, err := m.Start(); err != nil {
			return fmt.Errorf("restore old running revision: %w", err)
		}
	}
	return nil
}
