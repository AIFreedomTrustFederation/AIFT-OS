package nativerepo

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupRepo(t *testing.T) (*Registry, string, string, string) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	remote := filepath.Join(root, "remote.git")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, worktree, "init", "-b", "main")
	gitT(t, worktree, "config", "user.email", "aift@example.invalid")
	gitT(t, worktree, "config", "user.name", "AIFT Test")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, worktree, "add", "-A")
	gitT(t, worktree, "commit", "-m", "base")
	if err := os.MkdirAll(filepath.Dir(remote), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, worktree, "init", "--bare", remote)
	gitT(t, worktree, "remote", "add", "origin", remote)
	gitT(t, worktree, "push", "-u", "origin", "main")
	base := gitT(t, worktree, "rev-parse", "HEAD")
	reg, err := LoadRegistry(`{"fixture":{"worktree":` + string(mustJSON(worktree)) + `,"remote":` + string(mustJSON(remote)) + `,"defaultBranch":"main"}}`)
	if err != nil {
		t.Fatal(err)
	}
	return reg, worktree, remote, base
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestPrepareExecuteReadback(t *testing.T) {
	reg, worktree, remote, base := setupRepo(t)
	c, err := Prepare(reg, "fixture", base, "hfs10/candidate", map[string]string{
		"docs/hfs10.txt": "native execution under lease\n",
		"README.md":      "base\nnative execution under lease\n",
	}, "Add HFS-10 native execution probe")
	if err != nil {
		t.Fatal(err)
	}
	if c.Commit == base || c.Parent != base || !strings.HasPrefix(c.Digest, "sha256:") {
		t.Fatalf("unexpected candidate: %+v", c)
	}
	out, err := Execute(reg, "fixture", "", "main", base, c.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "committed" || out.Commit != c.Commit {
		t.Fatalf("outcome: %+v", out)
	}
	rb, err := ReadbackRemote(reg, "fixture", remote, "main", c.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if !rb.Matches || rb.Commit != c.Commit || rb.Digest != c.Digest {
		t.Fatalf("readback: %+v candidate %+v", rb, c)
	}
	// The worktree itself must still be clean: prepare used a detached temp worktree.
	if dirty := gitT(t, worktree, "status", "--porcelain"); dirty != "" {
		t.Fatalf("prepare dirtyed worktree: %q", dirty)
	}
}

func TestTargetMoveAbortsWithoutForce(t *testing.T) {
	reg, worktree, remote, base := setupRepo(t)
	c, err := Prepare(reg, "fixture", base, "hfs10/candidate", map[string]string{"a.txt": "a\n"}, "candidate")
	if err != nil {
		t.Fatal(err)
	}
	// Move the remote branch independently, as another agent would.
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, worktree, "worktree", "add", "--detach", other, base)
	gitT(t, other, "config", "user.email", "aift@example.invalid")
	gitT(t, other, "config", "user.name", "AIFT Test")
	if err := os.WriteFile(filepath.Join(other, "other.txt"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, other, "add", "-A")
	gitT(t, other, "commit", "-m", "other")
	gitT(t, other, "push", "origin", "HEAD:main")
	moved := gitT(t, other, "rev-parse", "HEAD")

	out, err := Execute(reg, "fixture", "", "main", base, c.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "aborted" {
		t.Fatalf("expected aborted, got %+v", out)
	}
	head := gitT(t, remote, "rev-parse", "refs/heads/main")
	if head != moved {
		t.Fatalf("target was force-moved: got %s want %s", head, moved)
	}
}

func TestUnsafeAndSecretInputsRejected(t *testing.T) {
	reg, _, _, base := setupRepo(t)
	if _, err := Prepare(reg, "fixture", base, "x", map[string]string{"../evil": "x"}, "evil"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if _, err := Prepare(reg, "fixture", base, "x", map[string]string{"ok.txt": "ghp_" + strings.Repeat("a", 30)}, "secret"); err == nil {
		t.Fatal("credential-looking content accepted")
	}
	if _, err := Prepare(reg, "missing", base, "x", map[string]string{"ok.txt": "x"}, "x"); err == nil {
		t.Fatal("unknown repository accepted")
	}
}
