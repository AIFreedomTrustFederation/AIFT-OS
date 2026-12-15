package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/modulectl"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func TestModuleMutationClassifierIncludesBackupRestore(t *testing.T) {
	for _, op := range []string{"backup", "restore", "upgrade", "recover", "remove", "restart", "install", "configure", "initialize", "start", "stop"} {
		if !isMutation(op) {
			t.Errorf("mutation %s classified read-only", op)
		}
	}
	for _, op := range []string{"list", "inspect", "diagnose"} {
		if isMutation(op) {
			t.Errorf("observation %s classified mutation", op)
		}
	}
}

func TestModuleCLIBackupAndTransactionDenial(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "artifact")
	data := []byte("disposable fixture artifact")
	if err := os.WriteFile(binary, data, 0700); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	spec := modulectl.Spec{Schema: modulectl.Schema, ID: "fixture", Version: "1.0.0", Binary: binary, Digest: digest, StateDir: filepath.Join(root, "data")}
	specPath := filepath.Join(root, "spec.json")
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	lifecycleRoot := filepath.Join(root, "modules")
	storePath := filepath.Join(root, "leases")
	store, err := monolithic0de.Open(storePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(op string, extra ...string) error {
		return runModules(append([]string{op, "--root", lifecycleRoot, "--spec", specPath}, extra...))
	}
	grant := func(op string) []string {
		t.Helper()
		lease, _, err := store.Acquire(monolithic0de.AcquireRequest{Holder: "fixture-operator", Scope: "module/fixture/" + op, Revision: digest})
		if err != nil {
			t.Fatal(err)
		}
		return []string{"--lease", lease.ID, "--holder", lease.Holder, "--scope", lease.Scope, "--revision", lease.Revision, "--fencing", strconv.FormatInt(lease.Fencing, 10), "--ulp-store", storePath}
	}
	if err := run("install", grant("install")...); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"backup", "restore"} {
		if err := run(op); err == nil {
			t.Fatalf("%s accepted missing lease", op)
		}
	}
	backupGrant := grant("backup")
	if err := run("backup", backupGrant...); err != nil {
		t.Fatalf("authorized backup: %v", err)
	}
	backups, err := filepath.Glob(filepath.Join(lifecycleRoot, "fixture", "backups", "*", "manifest.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backup manifests = %v, error = %v", backups, err)
	}
	statePath := filepath.Join(lifecycleRoot, "fixture", "state.json")
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"upgrade", "restore", "recover"} {
		if err := run(op, grant(op)...); err == nil {
			t.Fatalf("%s accepted incomplete transaction authorization", op)
		}
	}
	if err := run("remove", append(grant("remove"), "--data-deletion")...); err == nil {
		t.Fatal("remove accepted missing independent destructive grant")
	}
	after, err := os.ReadFile(statePath)
	if err != nil || string(before) != string(after) {
		t.Fatalf("denied transaction changed state: %v", err)
	}
}

func TestModuleCLIUpgradeWithTransactionGrant(t *testing.T) {
	root := t.TempDir()
	oldBin := filepath.Join(root, "old-bin")
	newBin := filepath.Join(root, "new-bin")
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	digest := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	oldSpec := modulectl.Spec{Schema: modulectl.Schema, ID: "fixture", Version: "1.0.0", Binary: oldBin, Digest: digest(oldBin), Health: "true", StateDir: filepath.Join(root, "state"), Config: map[string]string{"state_dir": filepath.Join(root, "state")}}
	specPath := filepath.Join(root, "spec.json")
	raw, _ := json.Marshal(oldSpec)
	if err := os.WriteFile(specPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	newSpec := oldSpec
	newSpec.Version = "2.0.0"
	newSpec.Binary = newBin
	newSpec.Digest = digest(newBin)
	newSpecPath := filepath.Join(root, "new-spec.json")
	raw, _ = json.Marshal(newSpec)
	if err := os.WriteFile(newSpecPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	lifecycleRoot := filepath.Join(root, "modules")
	storePath := filepath.Join(root, "leases")
	store, err := monolithic0de.Open(storePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(op string, extra ...string) error {
		args := []string{op, "--root", lifecycleRoot, "--spec", specPath}
		return runModules(append(args, extra...))
	}
	grant := func(op string) []string {
		lease, _, err := store.Acquire(monolithic0de.AcquireRequest{Holder: "fixture-operator", Scope: "module/fixture/" + op, Revision: digest(oldBin), TTL: 600 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return []string{"--lease", lease.ID, "--holder", lease.Holder, "--scope", lease.Scope, "--revision", lease.Revision, "--fencing", strconv.FormatInt(lease.Fencing, 10), "--ulp-store", storePath}
	}
	if err := run("install", grant("install")...); err != nil {
		t.Fatalf("install: %v", err)
	}
	stateData, err := os.ReadFile(filepath.Join(lifecycleRoot, "fixture", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Digest string `json:"digest"`
	}
	if err := json.Unmarshal(stateData, &state); err != nil {
		t.Fatal(err)
	}
	lease, _, err := store.Acquire(monolithic0de.AcquireRequest{Holder: "fixture-operator", Scope: "module/fixture/upgrade", Revision: state.Digest, TTL: 600 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	g, err := modulectl.IssueTransactionGrant(lifecycleRoot, store, lease, state.Digest, newSpec.Digest, []string{"upgrade", "rollback", "stop", "start"}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	grantPath := filepath.Join(root, "grant.json")
	raw, _ = json.Marshal(g)
	if err := os.WriteFile(grantPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("upgrade", "--to-spec", newSpecPath, "--grant", grantPath, "--ulp-store", storePath); err != nil {
		t.Fatalf("upgrade with transaction grant: %v", err)
	}
	stateData, _ = os.ReadFile(filepath.Join(lifecycleRoot, "fixture", "state.json"))
	if !strings.Contains(string(stateData), `"2.0.0"`) {
		t.Fatalf("state did not upgrade: %s", stateData)
	}
}
