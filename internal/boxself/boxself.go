// Package boxself is what the long-running agent tells the box's other
// processes about itself, through two small files under
// <data>/monitor/: its own reference (self.json), the label its lease
// locks name and its metrics publish under, and, on a group box, which box
// of the group drills each HA host (verify-assign.json). The nightly
// restore drill (carlos ops hibernate-verify) reads both; it cannot work
// either out for itself.
//
// Both files, and the drill's local copy of its record that the agent's
// alerts read (dbverify.LocalPath), go through ReadFile and WriteFile:
// on Linux no symlink is followed in any component of the path, only a
// regular file with one link is read, a read is capped, and a write
// stages under a random name in a fresh private directory beside the
// target, syncs it, sets mode 0644 and renames it into place, never over
// anything but a regular file. The drill, which runs as the same user,
// reads one version or the other and never half of one. The agent and the
// drill run as user carlos in their units, but nothing here relies on it:
// a process running as root follows no path the carlos user can plant.
// Elsewhere every read and write is refused (ErrUnsupported).
package boxself

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	dirName    = "monitor"
	selfName   = "self.json"
	assignName = "verify-assign.json"
	// maxSelf bounds self.json, a few dozen bytes. maxAssign bounds the
	// assignment, which names every HA host once (about 60 bytes each);
	// WriteAssignment refuses one over it, so the agent says so rather
	// than the drill finding a file it will not read.
	maxSelf   = 64 << 10
	maxAssign = 1 << 20
)

// staleStage is how old a write's staging directory must be before a
// later write, or the agent at start, removes it as a crashed write's
// leftover. A write takes milliseconds; ten minutes leaves any write in
// progress, the agent's or the drill's, alone.
const staleStage = 10 * time.Minute

// ReapStaging removes the staging directories crashed writes left in
// <data>/monitor (WriteFile also does before every write). The agent calls
// it at start. Only this process's euid's stages older than ten minutes
// go; nothing outside <data>/monitor is looked at.
func ReapStaging(dataDir string) error {
	return reapStaging(filepath.Dir(SelfPath(dataDir)))
}

// ErrUnsafe refuses a monitor file that is not a regular file with one
// link reached without following a symlink, a write over anything but a
// regular file, and a read over its cap.
var ErrUnsafe = errors.New("boxself: not a regular file reached without a symlink, or over its size")

// ErrUnsupported is every read and write on a system other than Linux:
// the agent and the drill run only there.
var ErrUnsupported = errors.New("boxself: the monitor files are read and written only on Linux")

// Self is this box as the agent names it.
type Self struct {
	// Ref is the box's reference: the label its metrics publish under,
	// which is the reference its lease locks name.
	Ref string
	// Group is a box its region's group launched (CARLOS_BOX_REFERENCE
	// is group): its drill tests only the hosts its assignment names.
	Group bool
	// At is when the agent wrote it. The agent rewrites the record every
	// few minutes, so a record that stops being rewritten (a write that
	// fails and cannot withdraw the old one either) goes stale rather
	// than standing in for this box (ReadFresh).
	At time.Time
}

// ErrStale is ReadFresh's refusal of a record too old, from the future,
// or with no time.
var ErrStale = errors.New("boxself: the agent's record of this box is not fresh")

// futureSkew is how far ahead of now a record's time may be.
const futureSkew = time.Minute

// Assignment is a group box's view of which box drills each HA host.
type Assignment struct {
	// At is when the agent computed it.
	At time.Time
	// Hosts maps each HA host to the reference of the box that drills it.
	Hosts map[string]string
	// Unknown are the HA hosts whose serving view was not usable or named
	// no serving box, sorted.
	Unknown []string
}

// SelfPath and AssignmentPath are the two files under dataDir.
func SelfPath(dataDir string) string { return filepath.Join(dataDir, dirName, selfName) }

func AssignmentPath(dataDir string) string { return filepath.Join(dataDir, dirName, assignName) }

type selfDoc struct {
	V     int       `json:"v"`
	Ref   string    `json:"ref"`
	Group bool      `json:"group"`
	At    time.Time `json:"at"`
}

type assignDoc struct {
	V       int               `json:"v"`
	At      time.Time         `json:"at"`
	Hosts   map[string]string `json:"hosts"`
	Unknown []string          `json:"unknown"`
}

// ValidRef reports whether ref can be a box reference: non-empty, at most
// 128 bytes, printable, with no space, slash or backslash, and not "." or
// "..", so it is safe as one segment of a bucket key or a path.
func ValidRef(ref string) bool {
	if ref == "" || len(ref) > 128 || ref == "." || ref == ".." {
		return false
	}
	for _, r := range ref {
		if r == '/' || r == '\\' || unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// Write records s as this box's self, replacing any earlier record. It
// refuses a reference ValidRef refuses and a zero At. A write that fails, refused or
// not, also removes any earlier record, so Read finds none rather than a
// reference or group mode this box no longer has; the error then says
// if that removal failed too.
func Write(dataDir string, s Self) error {
	err := writeSelf(dataDir, s)
	if err == nil {
		return nil
	}
	if rerr := remove(SelfPath(dataDir)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return errors.Join(err, fmt.Errorf("boxself: the earlier record could not be removed either: %w", rerr))
	}
	return err
}

func writeSelf(dataDir string, s Self) error {
	if !ValidRef(s.Ref) {
		return fmt.Errorf("boxself: %q is not a box reference", s.Ref)
	}
	if s.At.IsZero() {
		return errors.New("boxself: a record with no time")
	}
	body, err := json.Marshal(selfDoc{V: 1, Ref: s.Ref, Group: s.Group, At: s.At.UTC()})
	if err != nil {
		return err
	}
	return WriteFile(SelfPath(dataDir), body, maxSelf)
}

// Read is the self Write last recorded. An error wrapping os.ErrNotExist
// means the agent has not written one; any other error is a record that
// is not one (wrong version, a reference ValidRef refuses, not JSON).
func Read(dataDir string) (Self, error) {
	var d selfDoc
	if err := readStrict(SelfPath(dataDir), maxSelf, &d); err != nil {
		return Self{}, err
	}
	if d.V != 1 {
		return Self{}, fmt.Errorf("boxself: %s is version %d, want 1", SelfPath(dataDir), d.V)
	}
	if !ValidRef(d.Ref) {
		return Self{}, fmt.Errorf("boxself: %s names %q, which is not a box reference", SelfPath(dataDir), d.Ref)
	}
	return Self{Ref: d.Ref, Group: d.Group, At: d.At}, nil
}

// ReadFresh is Read, refusing with ErrStale a record whose time is zero,
// more than maxAge before now, or more than a minute after it. The drill
// reads its box's self through it: a record the agent has stopped
// rewriting names no box.
func ReadFresh(dataDir string, now time.Time, maxAge time.Duration) (Self, error) {
	s, err := Read(dataDir)
	if err != nil {
		return Self{}, err
	}
	if s.At.IsZero() || now.Sub(s.At) > maxAge || s.At.Sub(now) > futureSkew {
		return Self{}, fmt.Errorf("%w: %s was written at %s, now is %s, the limit %s", ErrStale, SelfPath(dataDir), s.At.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339), maxAge)
	}
	return s, nil
}

// WriteAssignment records a, replacing any earlier assignment. It refuses
// an assignment with no time, an empty host or a winner ValidRef refuses.
func WriteAssignment(dataDir string, a Assignment) error {
	if err := checkAssignment(a); err != nil {
		return err
	}
	hosts := a.Hosts
	if hosts == nil {
		hosts = map[string]string{}
	}
	unknown := slices.Clone(a.Unknown)
	if unknown == nil {
		unknown = []string{}
	}
	slices.Sort(unknown)
	body, err := json.Marshal(assignDoc{V: 1, At: a.At.UTC(), Hosts: hosts, Unknown: unknown})
	if err != nil {
		return err
	}
	return WriteFile(AssignmentPath(dataDir), body, maxAssign)
}

// ReadAssignment is the assignment WriteAssignment last recorded, with
// os.ErrNotExist (wrapped) when there is none: a fixed box, or a group
// box whose agent has not computed one yet.
func ReadAssignment(dataDir string) (Assignment, error) {
	var d assignDoc
	if err := readStrict(AssignmentPath(dataDir), maxAssign, &d); err != nil {
		return Assignment{}, err
	}
	if d.V != 1 {
		return Assignment{}, fmt.Errorf("boxself: %s is version %d, want 1", AssignmentPath(dataDir), d.V)
	}
	a := Assignment{At: d.At, Hosts: d.Hosts, Unknown: d.Unknown}
	if a.Hosts == nil {
		a.Hosts = map[string]string{}
	}
	if err := checkAssignment(a); err != nil {
		return Assignment{}, fmt.Errorf("%s: %w", AssignmentPath(dataDir), err)
	}
	return a, nil
}

func checkAssignment(a Assignment) error {
	if a.At.IsZero() {
		return errors.New("boxself: an assignment with no time")
	}
	for host, ref := range a.Hosts {
		if strings.TrimSpace(host) == "" {
			return errors.New("boxself: an assignment for an empty host")
		}
		if !ValidRef(ref) {
			return fmt.Errorf("boxself: %s assigned to %q, which is not a box reference", host, ref)
		}
	}
	for _, host := range a.Unknown {
		if strings.TrimSpace(host) == "" {
			return errors.New("boxself: an empty unknown host")
		}
	}
	return nil
}

// remove and write are removeFile and writeFile; a test makes them fail.
var (
	remove = removeFile
	write  = writeFile
)

// ReadFile is the body of the monitor file at path, at most max bytes.
// A missing file (or directory) is an error wrapping os.ErrNotExist; a
// symlink anywhere in the path, a file that is not regular or has more
// than one link, and one over max are ErrUnsafe.
func ReadFile(path string, max int) ([]byte, error) { return readFile(path, max) }

// WriteFile replaces the monitor file at path with body, creating its
// directory (0755) if needed: staged under a random name, synced, mode
// 0644 whatever the umask, and renamed into place. It refuses a body over
// max, and (ErrUnsafe) a path through a symlink or one that holds anything
// but a regular file.
func WriteFile(path string, body []byte, max int) error {
	if len(body) > max {
		return fmt.Errorf("%w: %s would be %d bytes, over %d", ErrUnsafe, path, len(body), max)
	}
	return write(path, body)
}

// RemoveFile removes the monitor file at path. A missing file (or
// directory) is an error wrapping os.ErrNotExist. No symlink is followed: a
// symlink at path itself is what is removed, and one in its directory is
// refused, as a directory at path is.
func RemoveFile(path string) error { return remove(path) }

// readStrict decodes the one JSON value at path into v, refusing unknown
// fields, a wrong type and anything but white space after the value.
func readStrict(path string, max int, v any) error {
	body, err := ReadFile(path, max)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("boxself: %s: %w", path, err)
	}
	// Exactly one value: anything after it but white space, a second
	// value, a stray } or ], or malformed bytes, is refused. (Decoder.More
	// reports false before a closing delimiter, so it cannot say this.)
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("boxself: %s: trailing data after the record", path)
	}
	return nil
}
