package nativerepo

import (
	"errors"
	"strings"
	"testing"
)

var badBranches = []string{
	"-x", "--receive-pack=sh", "a..b", "a:b", "a b", "a~1", "a^", "a?", "a*", "a[", `a\b`,
	"/a", "a/", "a//b", ".a", "a/.b", "a.lock", "a/b.lock", "a.", "@", "a@{b", "HEAD", "a\x00b", "a\nb",
	strings.Repeat("a", 256),
}

var goodBranches = []string{"main", "hfs10/candidate", "claude/m0-fix_2", "release-1.2", "feat/a.b"}

func TestValidBranchName(t *testing.T) {
	for _, b := range badBranches {
		if err := validBranch(b); !errors.Is(err, ErrInvalidCandidate) {
			t.Errorf("validBranch(%q) = %v, want ErrInvalidCandidate", b, err)
		}
	}
	for _, b := range goodBranches {
		if err := validBranch(b); err != nil {
			t.Errorf("validBranch(%q) = %v, want nil", b, err)
		}
	}
}

func TestEntryPointsRejectInvalidRefsBeforeGit(t *testing.T) {
	reg, _, _, base := setupRepo(t)
	full := strings.Repeat("a", 40)
	cases := []struct {
		name string
		call func() error
	}{
		{"prepare bad candidate branch", func() error {
			_, err := Prepare(reg, "fixture", base, "-x", map[string]string{"a.txt": "a"}, "m")
			return err
		}},
		{"prepare short base", func() error {
			_, err := Prepare(reg, "fixture", base[:12], "ok", map[string]string{"a.txt": "a"}, "m")
			return err
		}},
		{"execute option-like commit", func() error {
			_, err := Execute(reg, "fixture", "", "main", base, "--receive-pack=sh")
			return err
		}},
		{"execute ref-name base", func() error {
			_, err := Execute(reg, "fixture", "", "main", "HEAD", full)
			return err
		}},
		{"execute bad branch", func() error {
			_, err := Execute(reg, "fixture", "", "main:other", base, full)
			return err
		}},
		{"readback bad branch", func() error {
			_, err := ReadbackRemote(reg, "fixture", "", "a..b", full)
			return err
		}},
		{"readback non-hex expected", func() error {
			_, err := ReadbackRemote(reg, "fixture", "", "main", "main")
			return err
		}},
	}
	for _, c := range cases {
		if err := c.call(); !errors.Is(err, ErrInvalidCandidate) {
			t.Errorf("%s: err = %v, want ErrInvalidCandidate", c.name, err)
		}
	}
}
