package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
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
	dir := filepath.Join(root, moduleID, "transactions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	j := &TransactionJournal{path: filepath.Join(dir, txID+".jsonl")}
	data, err := os.ReadFile(j.path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, line := range splitLines(string(data)) {
		var e TxEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("corrupt transaction journal: %w", err)
		}
		j.lastHash = e.Hash
	}
	return j, nil
}

func (j *TransactionJournal) Append(txID, kind string, payload map[string]string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	entry := TxEntry{PrevHash: j.lastHash, TXID: txID, Kind: kind, Payload: payload, At: time.Now().UTC().Truncate(time.Second)}
	body, _ := json.Marshal(entry)
	sum := sha256.Sum256([]byte(entry.PrevHash + string(body)))
	entry.Hash = hex.EncodeToString(sum[:])
	line, _ := json.Marshal(entry)
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func (j *TransactionJournal) Read(txID string) ([]TxEntry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	data, err := os.ReadFile(j.path)
	if err != nil {
		return nil, err
	}
	var out []TxEntry
	for _, line := range splitLines(string(data)) {
		var e TxEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, err
		}
		if e.TXID == txID {
			out = append(out, e)
		}
	}
	return out, nil
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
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
		"journal_head_hash": c.journal.lastHash,
		"committed_at":      time.Now().UTC().Format(time.RFC3339),
	}
	data, _ := json.MarshalIndent(receipt, "", "  ")
	data = append(data, '\n')
	return os.WriteFile(c.journal.path+".receipt.json", data, 0600)
}

func (c *transactionContext) abort(reason string) error {
	if c == nil {
		return nil
	}
	return c.journal.Append(c.txID, "abort", map[string]string{"reason": reason, "target": c.target})
}
