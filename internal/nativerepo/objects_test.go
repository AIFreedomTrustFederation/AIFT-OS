package nativerepo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeObjectPreparation(t *testing.T) {
	_, repo, _, base := setupRepo(t)

	commit, err := prepareObjectCommit(
		repo, base, "native object candidate",
		map[string]string{
			"docs/native.txt": "native preparation\n",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if gitT(t, repo, "rev-parse", commit+"^") != base {
		t.Fatal("parent mismatch")
	}

	if gitT(t, repo, "rev-parse", "HEAD") != base {
		t.Fatal("HEAD changed")
	}

	if gitT(t, repo, "status", "--porcelain") != "" {
		t.Fatal("working tree changed")
	}

	if gitT(t, repo, "show", commit+":docs/native.txt") !=
		"native preparation" {
		t.Fatal("content mismatch")
	}

	if gitT(t, repo, "rev-parse",
		"refs/aift/candidates/"+commit) != commit {
		t.Fatal("candidate not retained")
	}
}

func TestNativeObjectRejectsSymlinks(t *testing.T) {
	_, repo, _, _ := setupRepo(t)

	if err := os.Symlink(
		"README.md", filepath.Join(repo, "link"),
	); err != nil {
		t.Fatal(err)
	}

	gitT(t, repo, "add", "link")
	gitT(t, repo, "commit", "-m", "symlink fixture")

	base := gitT(t, repo, "rev-parse", "HEAD")

	for _, name := range []string{
		"link", "link/child", "../escape", ".git/config",
	} {
		if _, err := prepareObjectCommit(
			repo, base, "unsafe",
			map[string]string{name: "rejected"},
		); err == nil {
			t.Fatalf("unsafe path accepted: %s", name)
		}
	}
}
