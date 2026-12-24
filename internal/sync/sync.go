package sync

import (
	"errors"
	"fmt"
	"strings"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/config"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/gitx"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/workspace"
)

func Safe(cfg config.Config) error {
	repos, err := workspace.FindRepos(cfg)
	if err != nil {
		return err
	}

	if len(repos) == 0 {
		return fmt.Errorf("no repositories found")
	}

	var failures []error

	for _, repo := range repos {
		if err := syncRepo(repo); err != nil {
			failures = append(failures,
				fmt.Errorf("%s: %w", repo.Name, err))
			fmt.Printf("%s: FAILED\n", repo.Name)
		}
	}

	return errors.Join(failures...)
}

func syncRepo(repo workspace.Repo) error {
	run := func(args ...string) (string, error) {
		return gitx.Run(repo.Path, args...)
	}

	status, err := run("status", "--porcelain")
	if err != nil {
		return fmt.Errorf("status failed: %w", err)
	}

	if strings.TrimSpace(status) != "" {
		fmt.Printf("%s: SKIPPED_DIRTY\n", repo.Name)
		return nil
	}

	branch, err := run("symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch == "" {
		return fmt.Errorf("no active branch")
	}

	if _, err := run("remote", "get-url", "origin"); err != nil {
		return fmt.Errorf("origin unavailable: %w", err)
	}

	before, err := run("rev-parse", "HEAD")
	if err != nil {
		return err
	}

	ref := "refs/heads/" + branch

	if _, err := run("fetch", "--no-tags", "origin", ref); err != nil {
		return fmt.Errorf("fetch failed: %w", err)
	}

	target, err := run("rev-parse", "FETCH_HEAD")
	if err != nil {
		return err
	}

	current, err := run("rev-parse", "HEAD")
	if err != nil || current != before {
		return fmt.Errorf("local revision changed")
	}

	status, err = run("status", "--porcelain")
	if err != nil || strings.TrimSpace(status) != "" {
		return fmt.Errorf("worktree changed during fetch")
	}

	if before == target {
		fmt.Printf("%s: CURRENT %s\n", repo.Name, before)
		return nil
	}

	if _, err := run("merge-base", "--is-ancestor", target, before); err == nil {
		fmt.Printf("%s: LOCAL_AHEAD_PRESERVED\n", repo.Name)
		return nil
	}

	if _, err := run("merge-base", "--is-ancestor", before, target); err != nil {
		return fmt.Errorf("divergent history preserved")
	}

	if _, err := run("merge", "--ff-only", target); err != nil {
		return fmt.Errorf("fast-forward failed: %w", err)
	}

	after, err := run("rev-parse", "HEAD")
	if err != nil || after != target {
		return fmt.Errorf("revision readback mismatch")
	}

	fmt.Printf("%s: UPDATED %s -> %s\n",
		repo.Name, before, after)

	return nil
}
