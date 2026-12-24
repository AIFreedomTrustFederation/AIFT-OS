package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/config"
)

func TestLinkedWorktreeDiscovery(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "linked")

	if err := os.MkdirAll(repo, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(repo, ".git"),
		[]byte("gitdir: /fixture/worktrees/linked\n"),
		0644,
	); err != nil {
		t.Fatal(err)
	}

	repos, err := FindRepos(config.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}

	if len(repos) != 1 || repos[0].Path != repo {
		t.Fatalf("unexpected discovery: %+v", repos)
	}
}

func TestMissingWorkspaceFails(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")

	if _, err := FindRepos(config.Config{Root: root}); err == nil {
		t.Fatal("missing workspace accepted")
	}
}

func TestFileWorkspaceFails(t *testing.T) {
	root := filepath.Join(t.TempDir(), "file")

	if err := os.WriteFile(root, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := FindRepos(config.Config{Root: root}); err == nil {
		t.Fatal("non-directory workspace accepted")
	}
}

func TestDuplicateRepositoryNamesPreserved(t *testing.T) {
	root := t.TempDir()

	for _, parent := range []string{"alpha", "beta"} {
		path := filepath.Join(root, parent, "repo", ".git")

		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}

	repos, err := FindRepos(config.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}

	if len(repos) != 2 || repos[0].Path == repos[1].Path {
		t.Fatalf("repository identity lost: %+v", repos)
	}
}
