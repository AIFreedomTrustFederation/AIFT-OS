package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/config"
)

type Repo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func FindRepos(cfg config.Config) ([]Repo, error) {
	var repos []Repo

	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}

	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("workspace is not a directory: %s", root)
	}

	err = filepath.WalkDir(root,
		func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return fmt.Errorf("workspace discovery %s: %w",
					path, walkErr)
			}

			if d.Name() == ".git" {
				if d.IsDir() || d.Type().IsRegular() {
					repoPath := filepath.Dir(path)
					repos = append(repos, Repo{
						Name: filepath.Base(repoPath),
						Path: repoPath,
					})
				}

				if d.IsDir() {
					return filepath.SkipDir
				}

				return nil
			}

			if !d.IsDir() {
				return nil
			}

			if path != root {
				switch d.Name() {
				case "node_modules", ".next", ".venv",
					"__pycache__", ".cache":
					return filepath.SkipDir
				}
			}

			return nil
		})

	if err != nil {
		return nil, err
	}

	sort.Slice(repos, func(i, j int) bool {
		if repos[i].Name == repos[j].Name {
			return repos[i].Path < repos[j].Path
		}
		return repos[i].Name < repos[j].Name
	})

	return repos, nil
}
