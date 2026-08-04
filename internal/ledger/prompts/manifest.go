package prompts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// stagingFileMode and stagingDirMode are the Global Constraint restated for
// the one directory store does not write for us: the staged corpus holds
// redacted material, and 0600/0700 is the whole of "and nothing looser".
// store gives no helper for this — a build's staged files are its own to
// write, with its own modes.
const (
	stagingFileMode os.FileMode = 0o600
	stagingDirMode  os.FileMode = 0o700
)

// staging accumulates a build's files in memory, hashes them as they are
// added, and writes them all at once. Holding the bytes is what makes the
// manifest possible — a manifest is a map of name → hash over files that must
// all already exist — and the corpus is capped at a few MiB by construction
// (ruling 5), so there is nothing here a build could not already afford.
type staging struct {
	dir   string
	names []string // insertion order, so the write order is deterministic
	files map[string][]byte
	shas  map[string]string
}

func newStaging(dir string) *staging {
	return &staging{dir: dir, files: map[string][]byte{}, shas: map[string]string{}}
}

// add records one corpus file. A duplicate name is a bug in the caller, not a
// silent overwrite: two files with the same logical name would leave the
// manifest naming one of them and the corpus holding the other.
func (s *staging) add(name string, data []byte) error {
	if _, ok := s.files[name]; ok {
		return fmt.Errorf("prompts: %s was staged twice", name)
	}
	s.names = append(s.names, name)
	s.files[name] = data
	s.shas[name] = sha256Hex(data)
	return nil
}

// bytes is the corpus's total size — what the payload publishes and what a
// publish will have to upload.
func (s *staging) bytes() int {
	n := 0
	for _, name := range s.names {
		n += len(s.files[name])
	}
	return n
}

// fileMap is the manifest's name → sha block.
func (s *staging) fileMap() map[string]string {
	out := make(map[string]string, len(s.shas))
	for k, v := range s.shas {
		out[k] = v
	}
	return out
}

// checkCaps refuses a corpus file the write door would refuse — BEFORE the
// chain has committed to anything. A blob over the cap discovered at publish
// time is an entry pointing at an object that could never be stored.
func (s *staging) checkCaps() error {
	names := append([]string(nil), s.names...)
	sort.Strings(names)
	for _, name := range names {
		if n := len(s.files[name]); n > maxCorpusFile {
			return fmt.Errorf("prompts: corpus file %s is %d bytes, over the %d byte blob cap — the write door would refuse it, so the build refuses first", name, n, maxCorpusFile)
		}
	}
	return nil
}

// write puts every staged file on disk, owner-only, in a directory that is
// itself owner-only. The directory has to be REAL (not a symlink) for
// leakscan.ScanDir to walk it, which is exactly what store.Staging returns.
func (s *staging) write() error {
	if err := os.MkdirAll(s.dir, stagingDirMode); err != nil {
		return fmt.Errorf("prompts: creating %s: %w", s.dir, err)
	}
	// MkdirAll's mode is masked by the caller's umask; force it rather than
	// trust the umask agrees (store.ensureDir's rule, applied here).
	if err := os.Chmod(s.dir, stagingDirMode); err != nil {
		return fmt.Errorf("prompts: chmod %s: %w", s.dir, err)
	}
	for _, name := range s.names {
		path := filepath.Join(s.dir, name)
		if err := os.WriteFile(path, s.files[name], stagingFileMode); err != nil {
			return fmt.Errorf("prompts: writing %s: %w", path, err)
		}
		// WriteFile only applies the mode when it CREATES the file, and its
		// mode is umask-masked either way. A staged file that came back
		// group-readable is the one failure this directory exists to prevent.
		if err := os.Chmod(path, stagingFileMode); err != nil {
			return fmt.Errorf("prompts: chmod %s: %w", path, err)
		}
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// marshalDoc encodes a whole-document corpus file (index.json, the manifest, a
// prompts shard). marshalLine encodes one <session>.jsonl line. Both turn HTML
// escaping OFF: a prompt containing `<` or `&` must publish as the contributor
// typed it rather than as `<`. Escaping is a RENDERING concern, and the
// page handles it by never using innerHTML; escaping here would corrupt the
// record instead of protecting anyone.
//
// marshalDoc indents, because "read the corpus before publishing it" is a
// runbook step and a single-line 2 MiB document is not readable. marshalLine
// does not, because the file's shape is one object per line.
func marshalDoc(v any) ([]byte, error) { return encode(v, true) }

func marshalLine(v any) ([]byte, error) { return encode(v, false) }

func encode(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("prompts: encoding: %w", err)
	}
	// Encode appends a newline. For a document that is the trailing newline
	// every other tool expects; for a jsonl line it IS the line terminator.
	return buf.Bytes(), nil
}
