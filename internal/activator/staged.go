package activator

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// verifyStaged checks, immediately before anything execs it, that path is
// an absolute regular file (never a link) whose sha256 is digest (spec §7.5
// step 3, §4.2). A staged copy is immutable once something refers to it
// (plan 4 refuses to restage over one), so this is the check that the bytes
// the attempt chose are the bytes on disk. An artifact that cannot be
// compared never runs: an empty or malformed digest refuses.
func verifyStaged(path, digest string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("staged path %q is not absolute", path)
	}
	if len(digest) != 2*sha256.Size {
		return fmt.Errorf("staged digest %q is not a sha256", digest)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("staged path %q is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(digest) {
		return fmt.Errorf("staged digest mismatch: have %s, want %s", got, strings.ToLower(digest))
	}
	return nil
}
