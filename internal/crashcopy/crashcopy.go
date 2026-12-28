// Package crashcopy is what a box keeps in mind of each storage generations
// instance's runs on it (#2176): the last one, so that the next start can
// tell whether it crashed, and the copies of the local data that crashes
// left. A start after a crash is from the store, so what the crashed run
// accepted and never uploaded is only in such a copy. A copy raises the
// box's ha_crash_copy alert for as long as it is there; only an operator
// removes one.
package crashcopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
)

// Version is the state's format. One of any other version is an error.
const Version = 1

const (
	maxState = 16 << 10
	suffix   = ".json"
)

// File is a file's identity and whether it was written: a change of owner
// or mode alone is not one.
type File struct {
	Inode   uint64 `json:"inode"`
	Size    uint64 `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
}

// LastRun is an instance's last start on the box.
type LastRun struct {
	// Lifetime is the instance's own: a deleted and recreated name is
	// another instance.
	Lifetime string `json:"lifetime"`
	// Gen is the generation the start took. The run is noted before
	// head.json names it, so one that did not get that far has a generation
	// that head.json does not name.
	Gen string `json:"gen"`
	// DB is the local database before the run opened it, zero when there
	// was none: while it is that, nothing has run.
	DB File `json:"db"`
	// Over is that the local data is no crash's: the run uploaded all of its
	// database, or failed before it served, or its copy has been seen to.
	Over bool `json:"over"`
}

// Copy is the local data one crash left. It is noted before it is moved to
// its own names, and its database is moved last: a copy whose database is
// there is whole.
type Copy struct {
	// Copy is the database's path, with its -wal beside it, and Files the
	// files directory's.
	Copy  string `json:"copy"`
	Files string `json:"files"`
	// At is when the start after the crash found the data, by the box.
	At time.Time `json:"at"`
	// Crashed is the generation the crashed run wrote. Started and TXID are
	// the generation the start after it took and the transaction it started
	// from.
	Crashed string `json:"crashed"`
	Started string `json:"started"`
	TXID    uint64 `json:"txid"`
	// DB is the database before it was moved: a move that was cut short is
	// finished only while that is still the one at the old name.
	DB File `json:"db"`
}

// There is whether the copy is there.
func (c Copy) There() (bool, error) {
	_, err := os.Lstat(c.Copy)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// State is all the box keeps in mind of one instance.
type State struct {
	V      int      `json:"v"`
	Host   string   `json:"host"`
	Last   *LastRun `json:"last_run,omitempty"`
	Copies []Copy   `json:"copies,omitempty"`
}

// Path is host's state under dir.
func Path(dir, host string) string { return filepath.Join(dir, host+suffix) }

// Load is host's state under dir, an empty one when there is none.
func Load(dir, host string) (State, error) {
	path := Path(dir, host)
	body, err := boxself.ReadFile(path, maxState)
	if errors.Is(err, fs.ErrNotExist) {
		return State{V: Version, Host: host}, nil
	}
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(body, &s); err != nil {
		return State{}, fmt.Errorf("%s: %w", path, err)
	}
	if s.V != Version || s.Host != host {
		return State{}, fmt.Errorf("%s: version %d for %q", path, s.V, s.Host)
	}
	return s, nil
}

// Save stores s under dir, durably.
func Save(dir string, s State) error {
	s.V = Version
	if s.Host == "" || s.Host != filepath.Base(s.Host) || strings.HasPrefix(s.Host, ".") {
		return fmt.Errorf("crash copy: %q is not a host", s.Host)
	}
	body, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return boxself.WriteFile(Path(dir, s.Host), append(body, '\n'), maxState)
}

// Kept is how many copies are there, by host, for each host with any. No
// directory is none. A copy that cannot be looked at counts, and so does,
// as one, a state that cannot be read; both are in the error too: they must
// neither hide the others nor go unnoticed.
func Kept(dir string) (map[string]int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	var errs []error
	for _, e := range entries {
		host, ok := strings.CutSuffix(e.Name(), suffix)
		if !ok || strings.HasPrefix(host, ".") {
			continue
		}
		s, err := Load(dir, host)
		if err != nil {
			errs = append(errs, err)
			out[host] = 1
			continue
		}
		for _, c := range s.Copies {
			there, err := c.There()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", Path(dir, host), err))
			}
			if there || err != nil {
				out[host]++
			}
		}
	}
	return out, errors.Join(errs...)
}
