// Package devbox holds the pieces of devbox mode that do not touch the
// network: link names and the durable record of who owns each one.
package devbox

import (
	"errors"
	"strings"
)

// maxLabel is the longest a single DNS label may be.
const maxLabel = 63

var (
	// ErrInvalidName means a name is not a single valid DNS label.
	ErrInvalidName = errors.New("devbox: invalid name")
	// ErrNoNameInBranch means a branch has no letters or digits to name a link.
	ErrNoNameInBranch = errors.New("devbox: no name in branch")
)

// ValidName reports whether name is a usable link name: one lower-case DNS
// label of 1 to 63 characters, letters, digits and hyphens, with no hyphen at
// either end. The wildcard certificate covers exactly one label, so dots are
// refused. Explicit names are checked as typed, never folded.
func ValidName(name string) error {
	if len(name) == 0 || len(name) > maxLabel {
		return ErrInvalidName
	}
	if name[0] == '-' || name[len(name)-1] == '-' {
		return ErrInvalidName
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return ErrInvalidName
		}
	}
	return nil
}

// NameFromBranch turns a git branch into a link name. It lower-cases the
// branch, turns each run of characters outside [a-z0-9] into one hyphen, trims
// hyphens from both ends, cuts to 63 characters and trims again. It returns
// ErrNoNameInBranch when nothing is left.
func NameFromBranch(branch string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToLower(branch) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if s := b.String(); s != "" && s[len(s)-1] != '-' {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > maxLabel {
		name = strings.TrimRight(name[:maxLabel], "-")
	}
	if name == "" {
		return "", ErrNoNameInBranch
	}
	return name, nil
}
