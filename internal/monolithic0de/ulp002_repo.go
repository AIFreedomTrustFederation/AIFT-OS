package monolithic0de

import (
	"encoding/json"
	"fmt"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nativerepo"
)

const (
	OpRepoPrepare  = "repository_prepare_candidate"
	OpRepoExecute  = "repository_execute"
	OpRepoReadback = "repository_readback"
)

// RepositoryPrepareRequest is the MCP/REST argument shape for preparing a
// candidate. The lease must be active and must bind the exact base revision,
// the repository scope and the prepare operation.
type RepositoryPrepareRequest struct {
	Repo            string            `json:"repo"`
	BaseRevision    string            `json:"baseRevision"`
	CandidateBranch string            `json:"candidateBranch"`
	Files           map[string]string `json:"files"`
	Message         string            `json:"message"`
	LeaseID         string            `json:"leaseId"`
	Fencing         int64             `json:"fencing"`
	Scope           string            `json:"scope"`
}

func (r *RepositoryPrepareRequest) validate() error {
	if r.Repo == "" || r.BaseRevision == "" || r.CandidateBranch == "" || r.Message == "" || r.LeaseID == "" || r.Scope == "" {
		return fmt.Errorf("%w: repository, baseRevision, candidateBranch, message, leaseId and scope are required", ErrInvalidRequest)
	}
	if r.Scope != "repo:"+r.Repo {
		return fmt.Errorf("%w: lease scope %q does not bind repository %q", ErrOperationDenied, r.Scope, r.Repo)
	}
	if len(r.Files) == 0 {
		return fmt.Errorf("%w: at least one file is required", ErrInvalidRequest)
	}
	return nil
}

type RepositoryExecuteRequest struct {
	Repo            string `json:"repo"`
	TargetBranch    string `json:"targetBranch"`
	BaseRevision    string `json:"baseRevision"`
	CandidateCommit string `json:"candidateCommit"`
	LeaseID         string `json:"leaseId"`
	Fencing         int64  `json:"fencing"`
	Scope           string `json:"scope"`
}

func (r *RepositoryExecuteRequest) validate() error {
	if r.Repo == "" || r.TargetBranch == "" || r.BaseRevision == "" || r.CandidateCommit == "" || r.LeaseID == "" || r.Scope == "" {
		return fmt.Errorf("%w: repository, targetBranch, baseRevision, candidateCommit, leaseId and scope are required", ErrInvalidRequest)
	}
	if r.Scope != "repo:"+r.Repo {
		return fmt.Errorf("%w: lease scope %q does not bind repository %q", ErrOperationDenied, r.Scope, r.Repo)
	}
	return nil
}

type RepositoryReadbackRequest struct {
	Repo           string `json:"repo"`
	Remote         string `json:"remote"`
	TargetBranch   string `json:"targetBranch"`
	ExpectedCommit string `json:"expectedCommit"`
	BaseRevision   string `json:"baseRevision"`
	LeaseID        string `json:"leaseId"`
	Fencing        int64  `json:"fencing"`
	Scope          string `json:"scope"`
}

func (r *RepositoryReadbackRequest) validate() error {
	if r.Repo == "" || r.TargetBranch == "" || r.ExpectedCommit == "" || r.Scope == "" {
		return fmt.Errorf("%w: repository, targetBranch, expectedCommit and scope are required", ErrInvalidRequest)
	}
	if r.Scope != "repo:"+r.Repo {
		return fmt.Errorf("%w: lease scope %q does not bind repository %q", ErrOperationDenied, r.Scope, r.Repo)
	}
	return nil
}

func (sv *server) repositoryPrepare(principal string, a map[string]any) (any, error) {
	var req RepositoryPrepareRequest
	if err := decodeArgs(a, &req); err != nil {
		return nil, err
	}
	if err := req.validate(); err != nil {
		return nil, err
	}
	d, rc, err := sv.s.AuthorizeTransaction(principal, TransactionRequest{
		LeaseID: req.LeaseID, Fencing: req.Fencing, Scope: req.Scope,
		Revision: req.BaseRevision, Operation: OpRepoPrepare,
	})
	if err != nil {
		return nil, err
	}
	if !d.Allowed {
		return nil, fmt.Errorf("%w: %s", ErrOperationDenied, d.Reason)
	}
	candidate, err := nativerepo.Prepare(sv.repos, req.Repo, req.BaseRevision, req.CandidateBranch, req.Files, req.Message)
	if err != nil {
		return nil, err
	}
	return map[string]any{"candidate": candidate, "authorization": rc}, nil
}

func (sv *server) repositoryExecute(principal string, a map[string]any) (any, error) {
	var req RepositoryExecuteRequest
	if err := decodeArgs(a, &req); err != nil {
		return nil, err
	}
	if err := req.validate(); err != nil {
		return nil, err
	}
	d, rc, err := sv.s.AuthorizeTransaction(principal, TransactionRequest{
		LeaseID: req.LeaseID, Fencing: req.Fencing, Scope: req.Scope,
		Revision: req.BaseRevision, Operation: OpRepoExecute,
	})
	if err != nil {
		return nil, err
	}
	if !d.Allowed {
		return nil, fmt.Errorf("%w: %s", ErrOperationDenied, d.Reason)
	}
	outcome, err := nativerepo.Execute(sv.repos, req.Repo, "", req.TargetBranch, req.BaseRevision, req.CandidateCommit)
	if err != nil {
		return nil, err
	}
	if outcome.State != "committed" {
		return nil, fmt.Errorf("nativerepo execute %s: %s", outcome.State, outcome.Message)
	}
	return map[string]any{"outcome": outcome, "authorization": rc}, nil
}

func (sv *server) repositoryReadback(principal string, a map[string]any) (any, error) {
	var req RepositoryReadbackRequest
	if err := decodeArgs(a, &req); err != nil {
		return nil, err
	}
	if err := req.validate(); err != nil {
		return nil, err
	}
	// A read-only operation can use standing delegated
	// authority without acquiring an execution lease.
	if req.LeaseID == "" {
		authority, err := sv.s.AuthorizeStandingRead(
			principal, req.Scope, OpRepoReadback,
		)
		if err != nil {
			return nil, err
		}

		rb, err := nativerepo.ReadbackRemote(
			sv.repos,
			req.Repo,
			"",
			req.TargetBranch,
			req.ExpectedCommit,
		)
		if err != nil {
			return nil, fmt.Errorf(
				"nativerepo readback: %w", err,
			)
		}

		return map[string]any{
			"readback":      rb,
			"authority":     authority,
			"authorityMode": "standing",
		}, nil
	}

	// Preserve the existing lease-based interface.
	d, rc, err := sv.s.AuthorizeTransaction(principal, TransactionRequest{
		LeaseID: req.LeaseID, Fencing: req.Fencing, Scope: req.Scope,
		Revision: req.BaseRevision, Operation: OpRepoReadback,
	})
	if err != nil {
		return nil, err
	}
	if !d.Allowed {
		return nil, fmt.Errorf("%w: %s", ErrOperationDenied, d.Reason)
	}
	rb, err := nativerepo.ReadbackRemote(sv.repos, req.Repo, "", req.TargetBranch, req.ExpectedCommit)
	if err != nil {
		return nil, fmt.Errorf("nativerepo readback: %w", err)
	}
	return map[string]any{"readback": rb, "authorization": rc}, nil
}

// decodeArgs decodes a JSON object into dst, rejecting non-object payloads.
func decodeArgs(a map[string]any, dst any) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	return nil
}
