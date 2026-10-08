package moves

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// journalVersion is the only journal format this code reads or writes. A
// file with any other version is refused, never reinterpreted.
const journalVersion = 1

const journalFile = "journal.json"

// Journal is the box-local record of how far one move operation has got on
// this box (§9.1, §9.2). A step that is Done is never redone after a
// restart; the value a step was marked with is whatever that step needs to
// resume (a digest, an id, a timestamp). Values are internal state, not
// operator copy.
type Journal struct {
	V         int               `json:"v"`
	Host      string            `json:"host"`
	Op        string            `json:"op"`
	Phase     string            `json:"phase,omitempty"`
	Steps     map[string]string `json:"steps,omitempty"`
	Attempt   int               `json:"attempt,omitempty"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// JournalDir is where one operation's journal lives on the box:
// <dataDir>/.moves/<host>/<op>/.
func JournalDir(dataDir, host, op string) string {
	return filepath.Join(dataDir, ".moves", host, op)
}

// journalName refuses a host or operation id that is empty or could leave
// its directory. Both come from console-issued records, but the journal
// path is built from them, so they are checked here as well.
func journalName(kind, s string) error {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\\x00") {
		return fmt.Errorf("moves journal: unusable %s %q", kind, s)
	}
	return nil
}

func journalNames(host, op string) error {
	if err := journalName("host", host); err != nil {
		return err
	}
	return journalName("op", op)
}

// ReadJournal loads the journal for (host, op). A journal that does not
// exist yet is an empty one. A file that exists but cannot be trusted
// (unreadable, not valid JSON, an unknown version, or naming a different
// host or op) is an error and never an empty journal: starting over could
// redo a step that already ran.
func ReadJournal(dataDir, host, op string) (*Journal, error) {
	if err := journalNames(host, op); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(JournalDir(dataDir, host, op), journalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return &Journal{V: journalVersion, Host: host, Op: op, Steps: map[string]string{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("moves journal %s/%s: %w", host, op, err)
	}
	var j Journal
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&j); err != nil {
		return nil, fmt.Errorf("moves journal %s/%s is corrupt: %w", host, op, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("moves journal %s/%s is corrupt: trailing data", host, op)
	}
	if j.V != journalVersion {
		return nil, fmt.Errorf("moves journal %s/%s: unknown version %d", host, op, j.V)
	}
	if j.Host != host || j.Op != op {
		return nil, fmt.Errorf("moves journal %s/%s names %s/%s", host, op, j.Host, j.Op)
	}
	if j.Steps == nil {
		j.Steps = map[string]string{}
	}
	return &j, nil
}

// Write stamps UpdatedAt and saves the journal: a temp file in the same
// directory, fsync, rename over the old file, then fsync of the directory,
// so a crash leaves either the old journal or the new one.
func (j *Journal) Write(dataDir string) error {
	if err := journalNames(j.Host, j.Op); err != nil {
		return err
	}
	if j.V == 0 {
		j.V = journalVersion
	}
	if j.V != journalVersion {
		return fmt.Errorf("moves journal %s/%s: unknown version %d", j.Host, j.Op, j.V)
	}
	j.UpdatedAt = time.Now().UTC()
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	dir := JournalDir(dataDir, j.Host, j.Op)
	created, err := missingDirs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A directory this call created is only durable once its parent's
	// entry is, so sync the parent of each one, or a crash could lose the
	// whole chain with the journal inside it.
	for _, c := range created {
		if err := syncDir(filepath.Dir(c)); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, journalFile+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, journalFile)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return syncDir(dir)
}

// missingDirs lists the directories at and above dir that do not exist yet,
// deepest first: the ones MkdirAll is about to create.
func missingDirs(dir string) ([]string, error) {
	var out []string
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		_, err := os.Lstat(p)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		out = append(out, p)
		if filepath.Dir(p) == p {
			return out, nil
		}
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Done reports whether step has been marked.
func (j *Journal) Done(step string) bool {
	_, ok := j.Steps[step]
	return ok
}

// Mark records step as done with value. It changes the in-memory journal
// only; Write makes it durable.
func (j *Journal) Mark(step, value string) {
	if j.Steps == nil {
		j.Steps = map[string]string{}
	}
	j.Steps[step] = value
}
