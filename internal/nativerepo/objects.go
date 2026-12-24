package nativerepo

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// prepareObjectCommit creates a candidate using the existing
// object database without checking out another working tree.
func prepareObjectCommit(
	repo, base, message string,
	files map[string]string,
) (string, error) {
	dir, err := os.MkdirTemp("", "aift-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)

	index := filepath.Join(dir, "index")

	env := make([]string, 0)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "GIT_") {
			env = append(env, item)
		}
	}

	env = append(env, "GIT_INDEX_FILE="+index)

	run := func(input string, args ...string) (string, error) {
		cmd := exec.Command(
			"git", append([]string{"-C", repo}, args...)...,
		)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)

		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf(
				"git %s: %w: %s",
				args[0], err, stderr.String(),
			)
		}
		return strings.TrimSpace(string(out)), nil
	}

	resolved, err := run("", "rev-parse", "--verify", base+"^{commit}")
	if err != nil || resolved != base {
		return "", fmt.Errorf("exact base commit required")
	}

	if _, err := run("", "read-tree", base); err != nil {
		return "", err
	}

	keys := make([]string, 0, len(files))

	for name := range files {
		if name == "" || name == "." ||
			path.IsAbs(name) ||
			path.Clean(name) != name ||
			strings.ContainsAny(name, "\\\x00\r\n\t") {
			return "", fmt.Errorf("unsafe path: %q", name)
		}

		for _, part := range strings.Split(name, "/") {
			if part == ".." ||
				strings.EqualFold(part, ".git") {
				return "", fmt.Errorf("unsafe path: %q", name)
			}
		}

		keys = append(keys, name)
	}

	sort.Strings(keys)

	for _, name := range keys {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, exists := files[parent]; exists {
				return "", fmt.Errorf("conflicting candidate paths: %s and %s", parent, name)
			}
		}
	}

	for _, name := range keys {
		mode := "100644"

		parts := strings.Split(name, "/")

		for i := range parts {
			p := strings.Join(parts[:i+1], "/")

			entry, err := run(
				"", "--literal-pathspecs",
				"ls-tree", base, "--", p,
			)
			if err != nil {
				return "", err
			}

			if entry == "" {
				continue
			}

			fields := strings.Fields(entry)
			if len(fields) < 3 {
				return "", fmt.Errorf("invalid tree entry")
			}

			if i < len(parts)-1 {
				if fields[0] != "040000" {
					return "", fmt.Errorf(
						"non-directory ancestor: %s", p,
					)
				}
			} else {
				switch fields[0] {
				case "100644", "100755":
					mode = fields[0]
				default:
					return "", fmt.Errorf(
						"unsupported target mode: %s", p,
					)
				}
			}
		}

		blob, err := run(
			files[name], "hash-object", "-w", "--stdin",
		)
		if err != nil {
			return "", err
		}

		if _, err := run(
			"", "update-index", "--add", "--cacheinfo",
			mode+","+blob+","+name,
		); err != nil {
			return "", err
		}
	}

	tree, err := run("", "write-tree")
	if err != nil {
		return "", err
	}

	commit, err := run(
		message+"\n", "-c", "user.name=AIFT Federation",
		"-c", "user.email=aift@localhost",
		"-c", "commit.gpgSign=false",
		"commit-tree", tree, "-p", base,
	)
	if err != nil {
		return "", err
	}

	// Retain the candidate against ordinary Git garbage collection.
	ref := "refs/aift/candidates/" + commit

	if _, err := run("", "update-ref", ref, commit); err != nil {
		return "", err
	}

	return commit, nil
}
