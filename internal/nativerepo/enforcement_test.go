package nativerepo

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestCandidateEnforcement(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	remote := filepath.Join(root, "remote.git")

	gitT(t, root, "init", "-b", "main", repo)
	gitT(t, root, "init", "--bare", remote)

	gitT(t, repo, "config", "user.name", "AIFT Test")
	gitT(t, repo, "config", "user.email", "aift@example.invalid")
	gitT(t, repo, "config", "commit.gpgsign", "false")
	gitT(t, repo, "commit", "--allow-empty", "-m", "base")
	gitT(t, repo, "push", remote, "main")

	base := gitT(t, repo, "rev-parse", "HEAD")

	raw, err := json.Marshal(map[string]any{
		"fixture/repo": map[string]string{
			"worktree":      repo,
			"remote":        remote,
			"defaultBranch": "main",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reg, err := LoadRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}

	candidate, err := Prepare(
		reg, "fixture/repo", base,
		"candidate/test",
		map[string]string{"native.txt": "verified\n"},
		"native candidate",
	)
	if err != nil {
		t.Fatal(err)
	}

	tree := gitT(t, repo, "rev-parse", candidate.Commit+"^{tree}")

	unretained := gitT(t, repo,
		"commit-tree", tree, "-p", base,
		"-m", "unregistered candidate",
	)

	indirect := gitT(t, repo,
		"commit-tree", tree, "-p", candidate.Commit,
		"-m", "indirect candidate",
	)

	gitT(t, repo, "update-ref",
		"refs/aift/candidates/"+indirect, indirect,
	)

	merge := gitT(t, repo,
		"commit-tree", tree,
		"-p", base, "-p", candidate.Commit,
		"-m", "merge candidate",
	)

	gitT(t, repo, "update-ref",
		"refs/aift/candidates/"+merge, merge,
	)

	cases := []struct {
		name   string
		branch string
		base   string
		commit string
		want   error
	}{
		{
			"unauthorized_branch",
			"unauthorized", base,
			candidate.Commit, ErrInvalidCandidate,
		},
		{
			"unretained_commit",
			"main", base,
			unretained, ErrInvalidCandidate,
		},
		{
			"indirect_descendant",
			"main", base,
			indirect, ErrStale,
		},
		{
			"merge_commit",
			"main", base,
			merge, ErrStale,
		},
		{
			"base_alias",
			"main", "HEAD",
			candidate.Commit, ErrInvalidCandidate,
		},
		{
			"candidate_alias",
			"main", base,
			"refs/aift/candidates/" + candidate.Commit,
			ErrInvalidCandidate,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Execute(
				reg, "fixture/repo", "",
				tc.branch, tc.base, tc.commit,
			)

			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}

			current := gitT(t, remote,
				"rev-parse", "refs/heads/main",
			)
			if current != base {
				t.Fatal("rejected operation changed remote")
			}

			refs := gitT(t, remote,
				"for-each-ref", "--format=%(refname)",
				"refs/heads/",
			)
			if refs != "refs/heads/main" {
				t.Fatal("unexpected remote branch created")
			}
		})
	}

	t.Run("conflicting_paths", func(t *testing.T) {
		_, err := Prepare(
			reg, "fixture/repo", base,
			"candidate/conflict",
			map[string]string{
				"conflict":       "file",
				"conflict/child": "child",
			},
			"conflicting paths",
		)
		if err == nil {
			t.Fatal("conflicting paths accepted")
		}
	})

	t.Run("authorized_candidate", func(t *testing.T) {
		out, err := Execute(
			reg, "fixture/repo", "",
			"main", base, candidate.Commit,
		)
		if err != nil {
			t.Fatal(err)
		}
		if out.State != "committed" ||
			out.Commit != candidate.Commit ||
			out.Digest != candidate.Digest {
			t.Fatalf("unexpected outcome: %+v", out)
		}
	})
}
