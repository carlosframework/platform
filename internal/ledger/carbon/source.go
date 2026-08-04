package carbon

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/status"
)

// The salt file: 32 hex-encoded random bytes, 0600, generated on first use.
//
// Ruling 11 is the whole design. The label space is 40x40 = 1600 name-pairs,
// so a label reveals nothing ON ITS OWN — but status.Label(hostname) would
// be a confirmation oracle: anyone with a guessed hostname can compute its
// label and check it against the public feed. internal/status's box labels
// hash a high-entropy machine id, which is why the same function is safe
// there and not here. Same word lists, so the deployment has one auditable
// label space; a different input, because 1600 buckets over 256 random bits
// is nothing at all and 1600 buckets over a guessable id is an index.
//
// The consequence, which belongs in the runbook rather than in a surprise:
// deleting this file changes the label forever and splits this machine's own
// history in the feed. That is honest — a wiped home directory IS a new
// source — but it is not reversible.
const (
	saltFileEnv  = "CARLOS_LEDGER_SOURCE_FILE"
	saltLabelEnv = "CARLOS_LEDGER_SOURCE"
	saltBytes    = 32
)

// labelRe is the shape an explicitly-carried label must take: exactly the
// name-pair status.Label produces. A machine may carry its label to a new
// home directory, but it may not put anything else in a published field.
var labelRe = regexp.MustCompile(`^[a-z]+-[a-z]+$`)

var saltRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSourceLabel reports whether s has the exact shape SourceLabel and
// $CARLOS_LEDGER_SOURCE both require: a name-pair like "ada-stargazing".
// Exported so the accrue verb can hold -source to the SAME check the env
// var already gets — without it, a typo'd -source would only ever meet
// Payload's laxer wire-shape allowlist (sourceRe: lowercase/digits/hyphens,
// no two-word shape required) and present as a brand-new source with none
// of that source's overlap protection, silently.
func ValidSourceLabel(s string) bool {
	return len(s) <= MaxSourceLabel && labelRe.MatchString(s)
}

// SourceFile is the path the salt lives at: $CARLOS_LEDGER_SOURCE_FILE, else
// ~/.carlos/ledger-source. Exported so the accrue verb can name it when it
// reports having generated one.
func SourceFile() (string, error) {
	if p := strings.TrimSpace(os.Getenv(saltFileEnv)); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("carbon: cannot locate the home directory holding ~/.carlos/ledger-source: %w", err)
	}
	return filepath.Join(home, ".carlos", "ledger-source"), nil
}

// SourceLabel returns this machine's anonymous, stable source label.
//
// $CARLOS_LEDGER_SOURCE overrides with a literal label for a machine that
// wants to carry its label somewhere else; it deliberately does NOT generate
// a salt file, because a machine that already has an identity should not be
// handed a second one it might silently fall back to.
//
// Otherwise the salt file is read, or generated on first use. A salt file
// that is not what this package wrote is a hard error: guessing a
// replacement would silently split the feed's history, which is exactly the
// failure the salt exists to make visible.
func SourceLabel() (string, error) {
	if lbl := strings.TrimSpace(os.Getenv(saltLabelEnv)); lbl != "" {
		if !labelRe.MatchString(lbl) || len(lbl) > MaxSourceLabel {
			return "", fmt.Errorf("carbon: %s=%q is not a name-pair label like ada-stargazing", saltLabelEnv, lbl)
		}
		return lbl, nil
	}

	path, err := SourceFile()
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		// Writing it 0600 is only half the guarantee: a salt file that was
		// restored from a backup, copied between machines, or created by an
		// earlier tool can be world-readable, and this package would happily
		// use it. Refuse in the same spirit as the corrupt-salt refusal —
		// loudly, naming the file and the fix — rather than silently
		// deriving a public label from a secret anyone on the box can read.
		return validateSaltFile(path, raw)
	case os.IsNotExist(err):
		salt, err := newSalt(path)
		if err != nil {
			return "", err
		}
		return status.Label(salt), nil
	default:
		return "", fmt.Errorf("carbon: reading %s: %w", path, err)
	}
}

// validateSaltFile checks an on-disk salt file's permissions and shape and
// derives the label it holds — the "file exists" half SourceLabel and
// PeekSourceLabel share byte-for-byte; only what happens when the file does
// NOT exist differs between them.
func validateSaltFile(path string, raw []byte) (string, error) {
	if fi, serr := os.Stat(path); serr != nil {
		return "", fmt.Errorf("carbon: %s: %w", path, serr)
	} else if perm := fi.Mode().Perm(); perm != 0o600 {
		return "", fmt.Errorf("carbon: %s is mode %04o, want 0600 — this salt is a secret whose only job is to make a public label reveal nothing; run: chmod 600 %s", path, perm, path)
	}
	salt := strings.TrimSpace(string(raw))
	if !saltRe.MatchString(salt) {
		return "", fmt.Errorf("carbon: %s does not hold a %d-byte hex salt — refusing to guess a replacement, which would silently split this machine's published history; move it aside deliberately if the label is meant to change", path, saltBytes)
	}
	return status.Label(salt), nil
}

// ErrNoSourceLabel is PeekSourceLabel's answer when no salt file exists yet
// and none was generated — the read-only counterpart to SourceLabel's
// generate-on-first-use default.
var ErrNoSourceLabel = errors.New("carbon: no source label yet")

// PeekSourceLabel is SourceLabel's read-only twin: it resolves
// $CARLOS_LEDGER_SOURCE and an existing, valid salt file exactly as
// SourceLabel does, with exactly the same errors for exactly the same
// reasons — but where SourceLabel generates a fresh salt file on first use,
// PeekSourceLabel returns ErrNoSourceLabel instead and touches no state at
// all. `carlos ledger check` is a reporting tool: it must be able to ask
// "does this machine have a source label yet" without the asking itself
// creating one — generating a salt file as a side effect of a status check
// nobody asked to mutate anything would be exactly the surprise the salt's
// own doc comment warns about.
func PeekSourceLabel() (string, error) {
	if lbl := strings.TrimSpace(os.Getenv(saltLabelEnv)); lbl != "" {
		if !labelRe.MatchString(lbl) || len(lbl) > MaxSourceLabel {
			return "", fmt.Errorf("carbon: %s=%q is not a name-pair label like ada-stargazing", saltLabelEnv, lbl)
		}
		return lbl, nil
	}

	path, err := SourceFile()
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		return validateSaltFile(path, raw)
	case os.IsNotExist(err):
		return "", ErrNoSourceLabel
	default:
		return "", fmt.Errorf("carbon: reading %s: %w", path, err)
	}
}

// newSalt generates and persists 32 random bytes, hex-encoded, and returns
// the hex. Written 0600 through a temp file in the same directory, the way
// credentialFile.save writes credentials: the salt is a secret whose only
// job is to make a public label reveal nothing, so a crash mid-write must
// not leave a truncated one, and it must never exist on disk — even for a
// moment — at a temp file's default permissions.
func newSalt(path string) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b := make([]byte, saltBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("carbon: generating a source salt: %w", err)
	}
	salt := hex.EncodeToString(b)

	tmp, err := os.CreateTemp(dir, ".ledger-source-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	// Chmod before the write, not after.
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.WriteString(salt + "\n"); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return salt, nil
}
