package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func digestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func transactionFixture(t *testing.T) (string, *Manager, Spec, Spec, string) {
	t.Helper()
	root := t.TempDir()
	oldBin := writeExecutable(t, filepath.Join(root, "old-bin"), "#!/bin/sh\nexit 0\n")
	newBin := writeExecutable(t, filepath.Join(root, "new-bin"), "#!/bin/sh\nexit 0\n")
	pid := filepath.Join(root, "svc.pid")
	start := "echo $$ > " + pid + "; trap 'exit 0' TERM; while :; do sleep 1; done"
	health := "test ! -f " + pid + " || kill -0 $(cat " + pid + ")"
	oldSpec := Spec{Schema: Schema, ID: "svc", Name: "Service", Version: "1.0.0", Binary: oldBin, Digest: digestFile(t, oldBin), Start: start, Health: health, StateDir: filepath.Join(root, "state"), Config: map[string]string{"state_dir": filepath.Join(root, "state")}}
	newSpec := oldSpec
	newSpec.Version = "2.0.0"
	newSpec.Binary = newBin
	newSpec.Digest = digestFile(t, newBin)
	return root, nil, oldSpec, newSpec, ""
}

func TestTransactionUpgradeCommitAndJournal(t *testing.T) {
	root, _, oldSpec, newSpec, _ := transactionFixture(t)
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Inspect()
	store, err := monolithic0de.Open(filepath.Join(root, "leases"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lease, _, err := store.Acquire(monolithic0de.AcquireRequest{Holder: "hermes", Scope: "module/svc/upgrade", Revision: st.Digest, TTL: 600 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := IssueTransactionGrant(root, store, lease, st.Digest, newSpec.Digest, []string{"upgrade", "rollback", "stop", "start"}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ta := &TransactionAuthorizer{Grant: *grant, Store: store}
	txMgr, err := New(oldSpec, root, ta)
	if err != nil {
		t.Fatal(err)
	}
	out, err := txMgr.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true})
	if err != nil {
		t.Fatalf("transaction upgrade: %v", err)
	}
	if out.Version != "2.0.0" || out.Phase != "running" {
		t.Fatalf("upgraded state = %+v", out)
	}
	entries, err := os.ReadDir(filepath.Join(root, "svc", "transactions"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("transaction journals = %v, err=%v", entries, err)
	}
	data, _ := os.ReadFile(filepath.Join(root, "svc", "transactions", entries[0].Name()))
	if !strings.Contains(string(data), `"commit"`) {
		t.Fatalf("transaction journal missing commit: %s", data)
	}
}

func TestTransactionUpgradeRollbacksFailedHealth(t *testing.T) {
	root, _, oldSpec, newSpec, _ := transactionFixture(t)
	newSpec.Health = "false"
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Inspect()
	store, _ := monolithic0de.Open(filepath.Join(root, "leases"), nil)
	lease, _, _ := store.Acquire(monolithic0de.AcquireRequest{Holder: "hermes", Scope: "module/svc/upgrade", Revision: st.Digest, TTL: 600 * time.Second})
	grant, err := IssueTransactionGrant(root, store, lease, st.Digest, newSpec.Digest, []string{"upgrade", "rollback", "stop", "start"}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ta := &TransactionAuthorizer{Grant: *grant, Store: store}
	txMgr, _ := New(oldSpec, root, ta)
	if _, err := txMgr.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err == nil {
		t.Fatalf("transaction upgrade accepted failing health")
	}
	out, _ := txMgr.Inspect()
	if out.Version != "1.0.0" || out.Phase != "running" {
		t.Fatalf("transaction rollback did not restore healthy old revision: %+v", out)
	}
	d, _ := txMgr.Diagnose()
	if !d.OK {
		t.Fatalf("rolled-back transaction module not healthy: %+v", d)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "svc", "transactions"))
	if len(entries) != 1 {
		t.Fatalf("transaction journals = %d", len(entries))
	}
	data, _ := os.ReadFile(filepath.Join(root, "svc", "transactions", entries[0].Name()))
	if !strings.Contains(string(data), `"abort"`) && !strings.Contains(string(data), `"rollback"`) {
		t.Fatalf("transaction journal missing rollback/abort: %s", data)
	}
}

func TestTransactionRestoreCommit(t *testing.T) {
	root, _, oldSpec, newSpec, _ := transactionFixture(t)
	m, err := New(oldSpec, root, StaticAuthorizer(allowAll))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Configure(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(); err != nil {
		t.Fatal(err)
	}
	backup, err := m.createBackup("pre-upgrade")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Upgrade(newSpec, UpgradeOptions{RollbackOnFailure: true}); err != nil {
		t.Fatal(err)
	}
	current, _ := m.Inspect()
	backupSpecData, err := os.ReadFile(filepath.Join(backup.Path, "spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	var backupSpec Spec
	if err := json.Unmarshal(backupSpecData, &backupSpec); err != nil {
		t.Fatal(err)
	}
	store, _ := monolithic0de.Open(filepath.Join(root, "leases"), nil)
	lease, _, _ := store.Acquire(monolithic0de.AcquireRequest{Holder: "hermes", Scope: "module/svc/restore", Revision: current.Digest, TTL: 600 * time.Second})
	grant, err := IssueTransactionGrant(root, store, lease, current.Digest, specRevision(backupSpec), []string{"restore", "recover", "stop", "start"}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ta := &TransactionAuthorizer{Grant: *grant, Store: store}
	txMgr, err := New(newSpec, root, ta)
	if err != nil {
		t.Fatal(err)
	}
	out, err := txMgr.Restore(backup.Path, RestoreOptions{Start: true})
	if err != nil {
		t.Fatalf("transaction restore: %v", err)
	}
	if out.Version != "1.0.0" || out.Phase != "running" {
		t.Fatalf("restored state = %+v", out)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "svc", "transactions"))
	foundCommit := false
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(root, "svc", "transactions", e.Name()))
		if strings.Contains(string(data), `"commit"`) {
			foundCommit = true
		}
	}
	if !foundCommit {
		t.Fatalf("restore transaction missing commit")
	}
	_ = backupSpecData
}
