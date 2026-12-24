package nativerepo

import (
	"fmt"
	"regexp"
	"strings"
)

// Branch names and object ids reach git as arguments, and the ULP-002
// repository tools take them from agents. They are checked here, before any
// git call, instead of relying on git to reject them: a value such as
// "a..b" is otherwise read by `git rev-parse` as a revision range, and a
// short or symbolic base would only fail later and less clearly.

var objectIDRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// validObjectID accepts only a full lowercase SHA-1 or SHA-256 object id.
func validObjectID(field, id string) error {
	if !objectIDRe.MatchString(id) {
		return fmt.Errorf("%w: %s must be a full object id", ErrInvalidCandidate, field)
	}
	return nil
}

// validBranch applies the rules of `git check-ref-format --branch` to a
// short branch name, plus a length cap and a refusal of "HEAD".
func validBranch(name string) error {
	bad := func(why string) error {
		return fmt.Errorf("%w: branch name %q %s", ErrInvalidCandidate, name, why)
	}
	switch {
	case name == "":
		return bad("is empty")
	case len(name) > 255:
		return bad("is longer than 255 bytes")
	case name == "HEAD" || name == "@":
		return bad("is reserved")
	case strings.HasPrefix(name, "-"):
		return bad("starts with '-'")
	case strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/"):
		return bad("starts or ends with '/'")
	case strings.HasSuffix(name, "."):
		return bad("ends with '.'")
	case strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{"):
		return bad("contains '..', '//' or '@{'")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return bad("contains a control, space or reserved character")
		}
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return bad("has a component starting with '.' or ending with '.lock'")
		}
	}
	return nil
}
