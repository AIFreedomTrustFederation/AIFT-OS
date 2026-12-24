package monolithic0de

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const gitIntentDriver = "git-conditional"

var gitIntentOID = regexp.MustCompile(
	`^([0-9a-f]{40}|[0-9a-f]{64})$`,
)

var gitIntentDigest = regexp.MustCompile(
	`^[0-9a-f]{64}$`,
)

type GitPublicationIntent struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Base       string `json:"base"`
	Candidate  string `json:"candidate"`
	TreeDigest string `json:"treeDigest"`
}

func (i GitPublicationIntent) validate() error {
	if i.Repository == "" ||
		i.Branch == "" ||
		strings.TrimSpace(i.Repository) != i.Repository ||
		strings.TrimSpace(i.Branch) != i.Branch ||
		strings.ContainsAny(i.Repository+i.Branch, "\x00\r\n") ||
		!gitIntentOID.MatchString(i.Base) ||
		!gitIntentOID.MatchString(i.Candidate) ||
		len(i.Base) != len(i.Candidate) ||
		i.Base == i.Candidate ||
		!gitIntentDigest.MatchString(i.TreeDigest) {
		return ErrInvalidRequest
	}
	return nil
}

// prepareGitIntent persists an immutable publication intent.
// It does not publish, mutate a Git ref, or authorize a
// subsequent execution without fresh lease validation.
func (s *Store) prepareGitIntent(
	principal string,
	auth TransactionRequest,
	key string,
	intent GitPublicationIntent,
) (*Transaction, error) {
	if err := intent.validate(); err != nil {
		return nil, err
	}

	if principal == "" ||
		key == "" ||
		len(key) > 256 ||
		auth.Operation != OpRepoExecute ||
		auth.Scope != "repo:"+intent.Repository ||
		auth.Revision != intent.Base {
		return nil, ErrInvalidRequest
	}

	if _, err := s.loadIssuer(); err != nil {
		return nil, err
	}

	params, err := json.Marshal(intent)
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(params)
	digest := hex.EncodeToString(sum[:])

	req := ExecuteRequest{
		LeaseID:        auth.LeaseID,
		Fencing:        auth.Fencing,
		Scope:          auth.Scope,
		Revision:       auth.Revision,
		Operation:      OpRepoExecute,
		ResourceID:     auth.Scope,
		IdempotencyKey: "git:" + key,
		Driver:         gitIntentDriver,
		Params:         params,
	}

	var out *Transaction

	err = s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)

		if st.Restricted {
			return fmt.Errorf(
				"%w: restricted store",
				ErrOperationDenied,
			)
		}

		l, err := s.txLeaseLocked(
			st, principal, req, now,
		)
		if err != nil {
			return err
		}

		if previous := st.Transactions[req.IdempotencyKey]; previous != nil {
			if previous.Principal != principal ||
				!previous.sameRequest(req) {
				return ErrConflict
			}

			copy := *previous
			copy.Params = append(
				json.RawMessage(nil),
				previous.Params...,
			)
			out = &copy
			return nil
		}

		t := newTransaction(
			req, l, principal, "prepared",
			now, "git intent sha256="+digest,
		)

		st.Transactions[req.IdempotencyKey] = t

		s.auditLocked(
			st, now,
			"git_intent_prepare", l,
			"prepared",
			"transaction="+t.ID+" digest="+digest,
		)

		copy := *t
		copy.Params = append(
			json.RawMessage(nil), t.Params...,
		)
		out = &copy

		return nil
	})

	if err != nil {
		return nil, err
	}
	return out, nil
}
