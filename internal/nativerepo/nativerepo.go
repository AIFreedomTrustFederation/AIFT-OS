// Package nativerepo implements the scoped native repository execution
// adapter used by ULP-002 MCP tools.
//
// It deliberately has no credentials and no network remotes of its own: the
// operator registers an explicit allowlist of worktree/remote pairs. A
// candidate is prepared in a detached worktree at the exact base revision,
// then published with a compare-and-swap push (--force-with-lease) so a moved
// target aborts instead of forcing. GitHub/HTTPS remotes are refused unless
// the operator registers them here; the gateway is the only component that
// ever holds a credential for them.
package nativerepo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	ErrRepoNotFound      = errors.New("nativerepo: repository not found")
	ErrUnsafePath        = errors.New("nativerepo: unsafe path")
	ErrDirty             = errors.New("nativerepo: worktree is dirty")
	ErrStale             = errors.New("nativerepo: base revision does not match the target")
	ErrUnsupportedRemote = errors.New("nativerepo: remote is not an authorized scoped remote")
	ErrTooLarge          = errors.New("nativerepo: file or archive too large")
	ErrInvalidCandidate  = errors.New("nativerepo: invalid candidate")
	ErrTargetMoved       = errors.New("nativerepo: target moved; aborted without forcing")
)

// Repo is an operator-registered native repository. Worktree is a clean
// checkout used to prepare candidates; Remote is the local bare remote (or an
// authorized local path) that execute updates with a conditional push.
type Repo struct {
	ID            string `json:"id"`
	Worktree      string `json:"worktree"`
	Remote        string `json:"remote"`
	DefaultBranch string `json:"defaultBranch"`
}

// Registry maps stable repository IDs to operator-registered paths. Agents
// never supply a filesystem path; they supply this ID.
type Registry struct {
	repos map[string]Repo
}

type registryFile map[string]struct {
	Worktree      string `json:"worktree"`
	Remote        string `json:"remote"`
	DefaultBranch string `json:"defaultBranch"`
}

// LoadRegistry parses a JSON object of repository ID -> registration.
func LoadRegistry(raw string) (*Registry, error) {
	var f registryFile
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return nil, fmt.Errorf("nativerepo: invalid registry: %w", err)
	}
	r := &Registry{repos: map[string]Repo{}}
	for id, v := range f {
		id = strings.TrimSpace(id)
		if id == "" || v.Worktree == "" || v.Remote == "" {
			return nil, fmt.Errorf("nativerepo: repository %q needs worktree and remote", id)
		}
		r.repos[id] = Repo{ID: id, Worktree: v.Worktree, Remote: v.Remote, DefaultBranch: v.DefaultBranch}
	}
	if len(r.repos) == 0 {
		return nil, errors.New("nativerepo: empty repository registry")
	}
	return r, nil
}

// Resolve returns a registered repository.
func (r *Registry) Resolve(id string) (Repo, error) {
	repo, ok := r.repos[id]
	if !ok {
		return Repo{}, fmt.Errorf("%w: %s", ErrRepoNotFound, id)
	}
	return repo, nil
}

type Candidate struct {
	RepoID          string    `json:"repoId"`
	Base            string    `json:"base"`
	CandidateBranch string    `json:"candidateBranch"`
	Commit          string    `json:"commit"`
	Tree            string    `json:"tree"`
	Parent          string    `json:"parent"`
	Digest          string    `json:"digest"`
	Message         string    `json:"message"`
	Files           []string  `json:"files"`
	PreparedAt      time.Time `json:"preparedAt"`
}

type Outcome struct {
	RepoID       string    `json:"repoId"`
	Remote       string    `json:"remote"`
	Branch       string    `json:"branch"`
	ExpectedBase string    `json:"expectedBase"`
	Commit       string    `json:"commit,omitempty"`
	Tree         string    `json:"tree,omitempty"`
	Digest       string    `json:"digest,omitempty"`
	State        string    `json:"state"` // committed|aborted|unresolved
	Message      string    `json:"message,omitempty"`
	At           time.Time `json:"at"`
}

type Readback struct {
	RepoID  string    `json:"repoId"`
	Remote  string    `json:"remote"`
	Branch  string    `json:"branch"`
	Commit  string    `json:"commit"`
	Tree    string    `json:"tree"`
	Digest  string    `json:"digest"`
	Matches bool      `json:"matches"`
	At      time.Time `json:"at"`
}

var (
	maxFiles     = 200
	maxFileBytes = 2 << 20
	maxMessage   = 4000
	fileRe       = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,240}$`)
	secretRe     = regexp.MustCompile(`(?i)(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY|xox[abprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|bearer\s+[A-Za-z0-9._~+/=-]{16,})`)
)

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func cleanRelPath(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	clean := filepath.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	if clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	if !fileRe.MatchString(clean) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	return clean, nil
}

func checkContent(name, content string) error {
	if len(content) > maxFileBytes {
		return fmt.Errorf("%w: %s (%d bytes)", ErrTooLarge, name, len(content))
	}
	if secretRe.MatchString(content) {
		return fmt.Errorf("%w: %s looks like a credential", ErrUnsafePath, name)
	}
	return nil
}

// Prepare creates a detached candidate worktree at base, writes files, commits
// and returns the candidate. It does not touch the target branch or remote.
func Prepare(r *Registry, repoID, base, candidateBranch string, files map[string]string, message string) (*Candidate, error) {
	if r == nil {
		return nil, errors.New("nativerepo: nil registry")
	}
	repo, err := r.Resolve(repoID)
	if err != nil {
		return nil, err
	}
	if base == "" || candidateBranch == "" {
		return nil, fmt.Errorf("%w: base and candidate branch are required", ErrInvalidCandidate)
	}
	if err := validObjectID("base", base); err != nil {
		return nil, err
	}
	if err := validBranch(candidateBranch); err != nil {
		return nil, err
	}
	if message == "" || len(message) > maxMessage {
		return nil, fmt.Errorf("%w: message must be 1..%d characters", ErrInvalidCandidate, maxMessage)
	}
	if secretRe.MatchString(message) {
		return nil, fmt.Errorf("%w: message looks like a credential", ErrUnsafePath)
	}
	if _, err := git(repo.Worktree, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("%w: %s is not a git worktree", ErrRepoNotFound, repo.Worktree)
	}
	if out, err := git(repo.Worktree, "status", "--porcelain"); err != nil || out != "" {
		return nil, fmt.Errorf("%w: %s", ErrDirty, repo.Worktree)
	}
	head, err := git(repo.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if head != base {
		return nil, fmt.Errorf("%w: worktree HEAD %s != base %s", ErrStale, head, base)
	}
	if len(files) == 0 || len(files) > maxFiles {
		return nil, fmt.Errorf("%w: need 1..%d files", ErrInvalidCandidate, maxFiles)
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		clean, err := cleanRelPath(p)
		if err != nil {
			return nil, err
		}
		if err := checkContent(clean, files[p]); err != nil {
			return nil, err
		}
		paths = append(paths, clean)
	}
	sort.Strings(paths)

	tmp, err := os.MkdirTemp("", "aift-nativerepo-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if _, err := git(repo.Worktree, "worktree", "add", "--detach", tmp, base); err != nil {
		return nil, err
	}
	defer func() { _, _ = git(repo.Worktree, "worktree", "remove", "--force", tmp) }()
	for _, p := range paths {
		dest := filepath.Join(tmp, p)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return nil, err
		}
		// The worktree is fresh, but a base commit may contain symlinks in
		// parent directories. Resolve and re-check containment before writing.
		parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrUnsafePath, p)
		}
		rel, err := filepath.Rel(tmp, parent)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("%w: %s", ErrUnsafePath, p)
		}
		if err := os.WriteFile(dest, []byte(files[p]), 0o644); err != nil {
			return nil, err
		}
	}
	if _, err := git(tmp, "add", "-A"); err != nil {
		return nil, err
	}
	if _, err := git(tmp, "-c", "user.name=AIFT Federation", "-c", "user.email=aift@localhost",
		"commit", "-m", message); err != nil {
		return nil, fmt.Errorf("nativerepo: candidate commit failed: %w", err)
	}
	commit, err := git(tmp, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	tree, err := git(tmp, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return nil, err
	}
	treeBytes, err := gitBytes(tmp, "cat-file", "tree", tree)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(treeBytes)
	return &Candidate{
		RepoID:          repo.ID,
		Base:            base,
		CandidateBranch: candidateBranch,
		Commit:          commit,
		Tree:            tree,
		Parent:          base,
		Digest:          "sha256:" + hex.EncodeToString(sum[:]),
		Message:         message,
		Files:           paths,
		PreparedAt:      time.Now().UTC(),
	}, nil
}

// gitWithOutput runs git and returns combined output even on failure, so
// callers can classify a rejected conditional push.
func gitWithOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String() + stderr.String())
	if err != nil {
		return out, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func gitBytes(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// Execute publishes a prepared candidate to the registered remote with a
// compare-and-swap push. A moved target returns aborted; nothing is forced.
func Execute(r *Registry, repoID, remote, branch, expectedBase, commit string) (*Outcome, error) {
	if r == nil {
		return nil, errors.New("nativerepo: nil registry")
	}
	repo, err := r.Resolve(repoID)
	if err != nil {
		return nil, err
	}
	if branch == "" || expectedBase == "" || commit == "" {
		return nil, fmt.Errorf("%w: branch, base and candidate commit are required", ErrInvalidCandidate)
	}
	if err := validBranch(branch); err != nil {
		return nil, err
	}
	if err := validObjectID("base", expectedBase); err != nil {
		return nil, err
	}
	if err := validObjectID("candidate commit", commit); err != nil {
		return nil, err
	}
	if remote == "" {
		remote = repo.Remote
	}
	if !samePath(remote, repo.Remote) {
		return nil, fmt.Errorf("%w: %s (only the registered remote is accepted)", ErrUnsupportedRemote, remote)
	}
	if _, err := git(remote, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("%w: %s is not a git repository", ErrRepoNotFound, remote)
	}
	// Refuse to push if the candidate does not descend from the expected base.
	mergeBase, err := git(repo.Worktree, "merge-base", expectedBase, commit)
	if err != nil || mergeBase != expectedBase {
		return nil, fmt.Errorf("%w: candidate is not based on %s", ErrStale, expectedBase)
	}
	out, err := gitWithOutput(repo.Worktree, "push", "--force-with-lease="+branch+":"+expectedBase, remote, commit+":refs/heads/"+branch)
	if err != nil {
		if strings.Contains(out, "stale info") || strings.Contains(out, "rejected") {
			return &Outcome{RepoID: repo.ID, Remote: remote, Branch: branch, ExpectedBase: expectedBase, State: "aborted", Message: firstLine(out), At: time.Now().UTC()}, nil
		}
		return &Outcome{RepoID: repo.ID, Remote: remote, Branch: branch, ExpectedBase: expectedBase, State: "unresolved", Message: firstLine(out), At: time.Now().UTC()}, err
	}
	rb, err := ReadbackRemote(r, repoID, remote, branch, commit)
	if err != nil {
		outcome := &Outcome{
			RepoID:       repo.ID,
			Remote:       remote,
			Branch:       branch,
			ExpectedBase: expectedBase,
			State:        "unresolved",
			Message:      err.Error(),
			At:           time.Now().UTC(),
		}
		if rb != nil {
			outcome.Commit = rb.Commit
			outcome.Tree = rb.Tree
			outcome.Digest = rb.Digest
		}
		return outcome, err
	}
	return &Outcome{
		RepoID: repo.ID, Remote: remote, Branch: branch, ExpectedBase: expectedBase,
		Commit: rb.Commit, Tree: rb.Tree, Digest: rb.Digest, State: "committed",
		Message: "conditional push accepted and read back", At: time.Now().UTC(),
	}, nil
}

// ReadbackRemote verifies the remote ref and returns the commit/tree digest.
func ReadbackRemote(r *Registry, repoID, remote, branch, expected string) (*Readback, error) {
	if r == nil {
		return nil, errors.New("nativerepo: nil registry")
	}
	repo, err := r.Resolve(repoID)
	if err != nil {
		return nil, err
	}
	if err := validBranch(branch); err != nil {
		return nil, err
	}
	if err := validObjectID("expected commit", expected); err != nil {
		return nil, err
	}
	if remote == "" {
		remote = repo.Remote
	}
	if !samePath(remote, repo.Remote) {
		return nil, fmt.Errorf("%w: %s (only the registered remote is accepted)", ErrUnsupportedRemote, remote)
	}
	commit, err := git(remote, "rev-parse", "--verify", "--end-of-options", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return nil, err
	}
	tree, err := git(remote, "rev-parse", commit+"^{tree}")
	if err != nil {
		return nil, err
	}
	treeBytes, err := gitBytes(remote, "cat-file", "tree", tree)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(treeBytes)
	rb := &Readback{RepoID: repo.ID, Remote: remote, Branch: branch, Commit: commit, Tree: tree,
		Digest: "sha256:" + hex.EncodeToString(sum[:]), Matches: commit == expected, At: time.Now().UTC()}
	if !rb.Matches {
		return rb, fmt.Errorf("%w: %s is %s, expected %s", ErrStale, branch, commit, expected)
	}
	return rb, nil
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 == nil && err2 == nil {
		return aa == bb
	}
	return a == b
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}
