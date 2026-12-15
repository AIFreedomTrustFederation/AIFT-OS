package modulectl

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type TxEntry struct {
	PrevHash string            `json:"prev_hash"`
	Hash     string            `json:"hash"`
	TXID     string            `json:"tx_id"`
	Kind     string            `json:"kind"`
	Payload  map[string]string `json:"payload,omitempty"`
	At       time.Time         `json:"at"`
}

type TransactionJournal struct {
	path     string
	mu       sync.Mutex
	lastHash string
}

func OpenModuleTransactionJournal(root, moduleID, txID string) (*TransactionJournal, error) {
	if !idPattern.MatchString(moduleID) || moduleID == "." || moduleID == ".." || txID == "" || filepath.Base(txID) != txID || txID == "." || txID == ".." {
		return nil, fmt.Errorf("invalid transaction journal identity")
	}
	dir := filepath.Join(root, moduleID, "transactions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	j := &TransactionJournal{path: filepath.Join(dir, txID+".jsonl")}
	entries, err := j.Read(txID)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(entries) > 0 {
		j.lastHash = entries[len(entries)-1].Hash
	}
	return j, nil
}

func txEntryHash(entry TxEntry) (string, error) {
	entry.Hash = ""
	body, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(entry.PrevHash + string(body)))
	return hex.EncodeToString(sum[:]), nil
}

func validateTxTransition(entries []TxEntry, kind string) error {
	if len(entries) == 0 && kind == "begin" {
		return nil
	}
	if len(entries) == 1 && entries[0].Kind == "begin" && (kind == "commit" || kind == "abort") {
		return nil
	}
	return fmt.Errorf("invalid transaction journal transition %q", kind)
}

func verifyTxJournal(data []byte, txID string) ([]TxEntry, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("incomplete transaction journal entry")
	}
	var entries []TxEntry
	prev := ""
	for _, line := range bytes.Split(data[:len(data)-1], []byte{'\n'}) {
		var entry TxEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("corrupt transaction journal: %w", err)
		}
		if entry.TXID != txID || entry.PrevHash != prev || entry.At.IsZero() {
			return nil, fmt.Errorf("transaction journal identity or chain mismatch")
		}
		if err := validateTxTransition(entries, entry.Kind); err != nil {
			return nil, err
		}
		hash, err := txEntryHash(entry)
		if err != nil || hash != entry.Hash {
			return nil, fmt.Errorf("transaction journal hash mismatch")
		}
		entries = append(entries, entry)
		prev = entry.Hash
	}
	return entries, nil
}

// Lock the journal inode across processes and re-read under the lock before
// appending. This protects evidence sequencing, not the entire lifecycle transaction.
func (j *TransactionJournal) Append(txID, kind string, payload map[string]string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if filepath.Base(j.path) != txID+".jsonl" {
		return fmt.Errorf("transaction journal identity mismatch")
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	data, err := os.ReadFile(j.path)
	if err != nil {
		return err
	}
	entries, err := verifyTxJournal(data, txID)
	if err != nil {
		return err
	}
	if err := validateTxTransition(entries, kind); err != nil {
		return err
	}
	prev := ""
	if len(entries) > 0 {
		prev = entries[len(entries)-1].Hash
	}
	entry := TxEntry{PrevHash: prev, TXID: txID, Kind: kind, Payload: payload, At: time.Now().UTC().Truncate(time.Second)}
	entry.Hash, err = txEntryHash(entry)
	if err != nil {
		return err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	j.lastHash = entry.Hash
	return syncTransactionDir(filepath.Dir(j.path))
}

func (j *TransactionJournal) Read(txID string) ([]TxEntry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if filepath.Base(j.path) != txID+".jsonl" {
		return nil, fmt.Errorf("transaction journal identity mismatch")
	}
	f, err := os.Open(j.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	data, err := os.ReadFile(j.path)
	if err != nil {
		return nil, err
	}
	return verifyTxJournal(data, txID)
}

func syncTransactionDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Publish a complete private record atomically, then persist its directory entry.
func writeTransactionRecord(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".transaction-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncTransactionDir(dir)
}

type transactionContext struct {
	ta      *TransactionAuthorizer
	journal *TransactionJournal
	txID    string
	source  string
	target  string
}

func beginUpgradeTransaction(m *Manager, st *State, target Spec) (*transactionContext, error) {
	ta, ok := m.Authorizer.(*TransactionAuthorizer)
	if !ok {
		return nil, nil
	}
	if err := ta.AuthorizeUpgrade(st, target); err != nil {
		return nil, err
	}
	source := stateRevision(st)
	targetRev := specRevision(target)
	txID := ta.Grant.GrantID + "-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	j, err := OpenModuleTransactionJournal(m.Root, st.ModuleID, txID)
	if err != nil {
		return nil, err
	}
	if err := j.Append(txID, "begin", map[string]string{"source": source, "target": targetRev, "grant": ta.Grant.GrantID}); err != nil {
		return nil, err
	}
	// Persist the transaction marker before any mutation so an interrupted
	// upgrade is distinguishable from a healthy revision.
	if _, err := m.withStateTarget("upgrade", targetRev, false, func(st *State) error {
		st.TransactionID = txID
		st.GrantID = ta.Grant.GrantID
		st.PreviousVersion = st.Version
		return nil
	}); err != nil {
		return nil, err
	}
	return &transactionContext{ta: ta, journal: j, txID: txID, source: source, target: targetRev}, nil
}

func (c *transactionContext) commit() error {
	if c == nil {
		return nil
	}
	if err := c.journal.Append(c.txID, "commit", map[string]string{"target": c.target}); err != nil {
		return err
	}
	entries, err := c.journal.Read(c.txID)
	if err != nil {
		return err
	}
	receipt := map[string]any{
		"schema":            "aift.module.transaction.receipt.v1",
		"transaction_id":    c.txID,
		"grant_id":          c.ta.Grant.GrantID,
		"module_id":         c.ta.Grant.ModuleID,
		"source_revision":   c.source,
		"target_revision":   c.target,
		"journal_entries":   len(entries),
		"journal_head_hash": entries[len(entries)-1].Hash,
		"committed_at":      time.Now().UTC().Format(time.RFC3339),
	}
	data, _ := json.MarshalIndent(receipt, "", "  ")
	data = append(data, '\n')
	return writeTransactionRecord(c.journal.path+".receipt.json", data)
}

func (c *transactionContext) abort(reason string) error {
	if c == nil {
		return nil
	}
	return c.journal.Append(c.txID, "abort", map[string]string{"reason": reason, "target": c.target})
}
