package sync

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/workspace"
)

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func fixtureWrite(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.WriteFile(
		filepath.Join(dir, name),
		[]byte(value), 0644,
	); err != nil {
		t.Fatal(err)
	}
}

func fixtureIdentity(t *testing.T, dir string) {
	t.Helper()
	fixtureGit(t, dir, "config", "user.name", "AIFT Test")
	fixtureGit(t, dir, "config", "user.email", "aift@example.invalid")
	fixtureGit(t, dir, "config", "commit.gpgsign", "false")
}

func syncFixture(t *testing.T) (workspace.Repo, string) {
	t.Helper()

	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	local := filepath.Join(root, "local")
	peer := filepath.Join(root, "peer")

	fixtureGit(t, root, "init", "--bare", "-b", "main", remote)
	fixtureGit(t, root, "init", "-b", "main", local)

	fixtureIdentity(t, local)
	fixtureWrite(t, local, "README.md", "base\n")

	fixtureGit(t, local, "add", "README.md")
	fixtureGit(t, local, "commit", "-m", "base")
	fixtureGit(t, local, "remote", "add", "origin", remote)
	fixtureGit(t, local, "push", "-u", "origin", "main")

	fixtureGit(t, root, "clone", remote, peer)
	fixtureIdentity(t, peer)

	return workspace.Repo{Name: "fixture", Path: local}, peer
}

func advanceFixture(t *testing.T, dir, name string) string {
	t.Helper()
	fixtureWrite(t, dir, name, name+"\n")
	fixtureGit(t, dir, "add", name)
	fixtureGit(t, dir, "commit", "-m", name)
	return fixtureGit(t, dir, "rev-parse", "HEAD")
}

func TestNativeSyncCurrent(t *testing.T) {
	repo, _ := syncFixture(t)
	before := fixtureGit(t, repo.Path, "rev-parse", "HEAD")

	if err := syncRepo(repo); err != nil {
		t.Fatal(err)
	}

	if fixtureGit(t, repo.Path, "rev-parse", "HEAD") != before {
		t.Fatal("current revision changed")
	}
}

func TestNativeSyncFastForward(t *testing.T) {
	repo, peer := syncFixture(t)
	target := advanceFixture(t, peer, "remote.txt")
	fixtureGit(t, peer, "push", "origin", "main")

	if err := syncRepo(repo); err != nil {
		t.Fatal(err)
	}

	if fixtureGit(t, repo.Path, "rev-parse", "HEAD") != target {
		t.Fatal("fast-forward target mismatch")
	}

	if fixtureGit(t, repo.Path, "status", "--porcelain") != "" {
		t.Fatal("unexpected worktree changes")
	}
}

func TestNativeSyncPreservesLocalAhead(t *testing.T) {
	repo, _ := syncFixture(t)
	before := advanceFixture(t, repo.Path, "local.txt")

	if err := syncRepo(repo); err != nil {
		t.Fatal(err)
	}

	if fixtureGit(t, repo.Path, "rev-parse", "HEAD") != before {
		t.Fatal("local commit lost")
	}
}

func TestNativeSyncRejectsDivergence(t *testing.T) {
	repo, peer := syncFixture(t)
	before := advanceFixture(t, repo.Path, "local.txt")

	advanceFixture(t, peer, "remote.txt")
	fixtureGit(t, peer, "push", "origin", "main")

	if err := syncRepo(repo); err == nil {
		t.Fatal("divergent history accepted")
	}

	if fixtureGit(t, repo.Path, "rev-parse", "HEAD") != before {
		t.Fatal("divergent local history changed")
	}
}

func TestNativeSyncPreservesDirtyWorktree(t *testing.T) {
	repo, peer := syncFixture(t)

	before := fixtureGit(t, repo.Path, "rev-parse", "HEAD")
	fixtureWrite(t, repo.Path, "README.md", "uncommitted\n")

	advanceFixture(t, peer, "remote.txt")
	fixtureGit(t, peer, "push", "origin", "main")

	if err := syncRepo(repo); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(filepath.Join(repo.Path, "README.md"))
	if err != nil || string(content) != "uncommitted\n" {
		t.Fatal("uncommitted work lost")
	}

	if fixtureGit(t, repo.Path, "rev-parse", "HEAD") != before {
		t.Fatal("dirty repository revision changed")
	}
}

func TestNativeSyncMissingOrigin(t *testing.T) {
	repo, _ := syncFixture(t)
	fixtureGit(t, repo.Path, "remote", "remove", "origin")

	if err := syncRepo(repo); err == nil {
		t.Fatal("missing origin accepted")
	}
}

func TestNativeSyncDetachedHead(t *testing.T) {
	repo, _ := syncFixture(t)
	fixtureGit(t, repo.Path, "checkout", "--detach")

	if err := syncRepo(repo); err == nil {
		t.Fatal("detached HEAD accepted")
	}
}
