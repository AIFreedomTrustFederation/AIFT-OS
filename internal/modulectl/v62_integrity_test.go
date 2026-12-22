package modulectl

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

func TestV62JournalRejectsTampering(t *testing.T) {
	root := t.TempDir()
	j, err := OpenModuleTransactionJournal(root, "svc", "tx")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append("tx", "begin", map[string]string{"target": "original"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(j.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(j.path, []byte(strings.ReplaceAll(string(data), "original", "altered")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Read("tx"); err == nil {
		t.Fatal("tampered payload accepted")
	}
	if _, err := OpenModuleTransactionJournal(root, "svc", "tx"); err == nil {
		t.Fatal("tampered journal reopened")
	}
	if err := j.Append("tx", "commit", nil); err == nil {
		t.Fatal("tampered journal extended")
	}
	if err := os.WriteFile(j.path, data[:len(data)-1], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Read("tx"); err == nil {
		t.Fatal("partial record accepted")
	}
}

func TestV62JournalConcurrentTerminalEntry(t *testing.T) {
	root := t.TempDir()
	a, err := OpenModuleTransactionJournal(root, "svc", "tx")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append("tx", "begin", nil); err != nil {
		t.Fatal(err)
	}
	b, err := OpenModuleTransactionJournal(root, "svc", "tx")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, j := range []*TransactionJournal{a, b} {
		wg.Add(1)
		go func(j *TransactionJournal) {
			defer wg.Done()
			results <- j.Append("tx", "commit", nil)
		}(j)
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("terminal successes = %d; want 1", success)
	}
	entries, err := a.Read("tx")
	if err != nil || len(entries) != 2 {
		t.Fatalf("terminal journal: %v, %v", entries, err)
	}
	if err := a.Append("other", "abort", nil); err == nil {
		t.Fatal("cross-transaction append accepted")
	}
}

func TestV62GrantRegistryAndScope(t *testing.T) {
	root := t.TempDir()
	store, err := monolithic0de.Open(filepath.Join(root, "leases"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lease, _, err := store.Acquire(monolithic0de.AcquireRequest{Holder: "test", Scope: "module/svc/upgrade", Revision: "source", TTL: 600 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := IssueTransactionGrant(root, store, lease, "source", "target", []string{"upgrade", "remove-data"}, time.Minute); err == nil {
		t.Fatal("cross-family operation admitted")
	}
	grant, err := IssueTransactionGrant(root, store, lease, "source", "target", []string{"upgrade", "rollback"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyIssuedTransactionGrant(root, *grant); err != nil {
		t.Fatal(err)
	}
	ta := &TransactionAuthorizer{Grant: *grant, Store: store, Root: root}
	m := Mutation{ModuleID: "svc", Operation: "upgrade", Revision: "source", TargetRevision: "target", Fencing: lease.Fencing}
	if err := ta.Authorize(m); err != nil {
		t.Fatal(err)
	}
	ta.Grant.TargetRevision = "altered"
	m.TargetRevision = "altered"
	if err := ta.Authorize(m); err == nil {
		t.Fatal("altered grant authorized")
	}
	if err := VerifyIssuedTransactionGrant(t.TempDir(), *grant); err == nil {
		t.Fatal("missing issuance record accepted")
	}
}
