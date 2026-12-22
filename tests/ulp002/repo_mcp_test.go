package ulp002acceptance

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mcpGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestULP002RepositoryMCP(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	remote := filepath.Join(root, "remote.git")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	mcpGit(t, worktree, "init", "-b", "main")
	mcpGit(t, worktree, "config", "user.email", "aift@example.invalid")
	mcpGit(t, worktree, "config", "user.name", "AIFT Test")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mcpGit(t, worktree, "add", "-A")
	mcpGit(t, worktree, "commit", "-m", "base")
	mcpGit(t, worktree, "init", "--bare", remote)
	mcpGit(t, worktree, "remote", "add", "origin", remote)
	mcpGit(t, worktree, "push", "-u", "origin", "main")
	base := mcpGit(t, worktree, "rev-parse", "HEAD")

	regPath := filepath.Join(root, "repos.json")
	reg, _ := json.Marshal(map[string]any{"fixture/repo": map[string]any{
		"worktree": worktree, "remote": remote, "defaultBranch": "main",
	}})
	if err := os.WriteFile(regPath, reg, 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t)
	h.repoRegistry = regPath
	h.stop()
	h.start()
	defer h.stop()

	op := h.enrollBearer("fixture:repo-operator")
	h.delegateScope("fixture:repo-operator", "repo:fixture/repo",
		"repository_prepare_candidate", "repository_execute", "repository_readback", "test")

	nextID := 0
	call := func(name string, args map[string]any) (map[string]any, bool) {
		t.Helper()
		nextID++
		r := op.do("POST", "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": nextID, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		}, "")
		if r.status != 200 {
			t.Fatalf("%s: HTTP %d %s", name, r.status, r.raw)
		}
		res, ok := r.body["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s: no result: %s", name, r.raw)
		}
		isErr, _ := res["isError"].(bool)
		sc, _ := res["structuredContent"].(map[string]any)
		return sc, isErr
	}

	if r := op.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"}}, ""); r.status != 200 || r.body["result"] == nil {
		t.Fatalf("initialize: %d %s", r.status, r.raw)
	}

	acq, isErr := call("ulp_lease_acquire", map[string]any{
		"scope": "repo:fixture/repo", "revision": base, "executing": true,
		"operations": []string{"repository_prepare_candidate", "repository_execute", "repository_readback", "test"},
	})
	if isErr {
		t.Fatalf("acquire: %v", acq)
	}
	lease := acq["lease"].(map[string]any)
	leaseID := lease["id"].(string)
	fence := int64(lease["fencing"].(float64))
	if lease["scope"] != "repo:fixture/repo" || lease["revision"] != base {
		t.Fatalf("lease binding: %v", lease)
	}
	defer op.do("POST", "/ulp/v2/leases/"+leaseID+"/release", map[string]any{"fencing": fence}, "")

	prep, isErr := call("ulp_repository_prepare_candidate", map[string]any{
		"repo": "fixture/repo", "baseRevision": base, "candidateBranch": "hfs10/candidate",
		"files":   map[string]any{"docs/hfs10.txt": "prepared under lease\n"},
		"message": "Prepare HFS-10 candidate", "leaseId": leaseID, "fencing": fence, "scope": "repo:fixture/repo",
	})
	if isErr {
		t.Fatalf("prepare: %v", prep)
	}
	candidate := prep["candidate"].(map[string]any)
	commit := candidate["commit"].(string)
	if commit == base || candidate["parent"] != base {
		t.Fatalf("candidate not based on base: %v", candidate)
	}

	execRes, isErr := call("ulp_repository_execute", map[string]any{
		"repo": "fixture/repo", "targetBranch": "main", "baseRevision": base,
		"candidateCommit": commit, "leaseId": leaseID, "fencing": fence, "scope": "repo:fixture/repo",
	})
	if isErr {
		t.Fatalf("execute: %v", execRes)
	}
	outcome := execRes["outcome"].(map[string]any)
	if outcome["state"] != "committed" || outcome["commit"] != commit {
		t.Fatalf("execute outcome: %v", outcome)
	}

	rb, isErr := call("ulp_repository_readback", map[string]any{
		"repo": "fixture/repo", "targetBranch": "main", "expectedCommit": commit,
		"baseRevision": base, "leaseId": leaseID, "fencing": fence, "scope": "repo:fixture/repo",
	})
	if isErr {
		t.Fatalf("readback: %v", rb)
	}
	read := rb["readback"].(map[string]any)
	if read["matches"] != true || read["commit"] != commit {
		t.Fatalf("readback mismatch: %v", read)
	}

	// Stale fencing must not authorize the same mutation.
	if _, isErr := call("ulp_repository_execute", map[string]any{
		"repo": "fixture/repo", "targetBranch": "main", "baseRevision": base,
		"candidateCommit": commit, "leaseId": leaseID, "fencing": fence - 1, "scope": "repo:fixture/repo",
	}); !isErr {
		t.Fatal("stale fencing was accepted")
	}
	// A scope that does not bind the repository must be refused before execution.
	if _, isErr := call("ulp_repository_prepare_candidate", map[string]any{
		"repo": "fixture/repo", "baseRevision": base, "candidateBranch": "other",
		"files": map[string]any{"x.txt": "x\n"}, "message": "wrong scope",
		"leaseId": leaseID, "fencing": fence, "scope": "repo:other/repo",
	}); !isErr {
		t.Fatal("unbound scope was accepted")
	}
	// An operation outside the delegation must be refused at acquisition.
	if _, isErr := call("ulp_lease_acquire", map[string]any{
		"scope": "repo:fixture-other/repo", "revision": base, "executing": true,
		"operations": []string{"merge"},
	}); !isErr {
		t.Fatal("undelegated operation was accepted")
	}
	// Concurrent acquisition on the same scope must fail closed.
	if _, isErr := call("ulp_lease_acquire", map[string]any{
		"scope": "repo:fixture/repo", "revision": base, "executing": true,
		"operations": []string{"repository_readback"},
	}); !isErr {
		t.Fatal("concurrent acquisition was accepted")
	}

	// Revoking the delegation revokes the lease and readback must fail closed.
	dl := h.cli("delegation", "list", "--principal", "fixture:repo-operator")["delegations"].([]any)
	for _, d := range dl {
		dm := d.(map[string]any)
		for _, s := range dm["scopes"].([]any) {
			if s == "repo:fixture/repo" {
				h.cli("delegation", "revoke", "--id", dm["id"].(string), "--by", "founder:acceptance-operator", "--reason", "repo mcp test")
			}
		}
	}
	if _, isErr := call("ulp_repository_readback", map[string]any{
		"repo": "fixture/repo", "targetBranch": "main", "expectedCommit": commit,
		"baseRevision": base, "leaseId": leaseID, "fencing": fence, "scope": "repo:fixture/repo",
	}); !isErr {
		t.Fatal("readback after delegation revocation was accepted")
	}
}
