package devbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"
)

// Kind says what a link serves.
type Kind string

const (
	KindLive   Kind = "live"
	KindFolder Kind = "folder"
	KindSocket Kind = "socket"
)

// Link is the record of one published name.
type Link struct {
	Name      string    `json:"name"`
	OwnerName string    `json:"ownerName"`
	OwnerUID  uint32    `json:"ownerUID"`
	Kind      Kind      `json:"kind"`
	Socket    string    `json:"socket,omitempty"`
	Allow     []string  `json:"allow,omitempty"`
	Port      int       `json:"port,omitempty"`     // live only
	Snapshot  string    `json:"snapshot,omitempty"` // folder only: current snapshot dir name
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
}

// Links is the durable record of who owns each name. One process writes the
// file; the mutex serialises that process's callers.
type Links struct {
	path  string
	mu    sync.Mutex
	links map[string]Link
}

type linksFile struct {
	Links []Link `json:"links"`
}

// OpenLinks loads the store at path. A missing file is an empty store and is
// created with mode 0600. A file that does not parse is an error and is left
// untouched.
func OpenLinks(path string) (*Links, error) {
	l := &Links{path: path, links: map[string]Link{}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := l.write(l.links); err != nil {
			return nil, err
		}
		return l, nil
	case err != nil:
		return nil, err
	}
	var f linksFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("devbox: read %s: %w", path, err)
	}
	for _, k := range f.Links {
		l.links[k.Name] = k
	}
	return l, nil
}

// Get returns the link called name.
func (l *Links) Get(name string) (Link, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.links[name]
	k.Allow = slices.Clone(k.Allow)
	return k, ok
}

// ErrUnsynced is what Put and Delete return, wrapped, when the new file was
// published (renamed into place) but the directory sync after the rename
// failed. The change is on disk and in memory: the store reads as updated,
// now and after a restart, only the rename may not survive a crash. A caller
// undoing its own work must undo this change too. Any other error means
// nothing changed, on disk or in memory.
var ErrUnsynced = errors.New("devbox: links file published but its directory sync failed")

// Put stores link, replacing any link of the same name, and writes the file
// durably before returning. If the write fails the store is unchanged, except
// for ErrUnsynced, when the store holds link.
func (l *Links) Put(link Link) error {
	if err := ValidName(link.Name); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.copyLocked()
	link.Allow = slices.Clone(link.Allow)
	next[link.Name] = link
	return l.commitLocked(next)
}

// Delete removes the link called name. A name that is not there is not an
// error. If the write fails the store is unchanged, except for ErrUnsynced,
// when name is gone.
func (l *Links) Delete(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.links[name]; !ok {
		return nil
	}
	next := l.copyLocked()
	delete(next, name)
	return l.commitLocked(next)
}

// commitLocked writes next and makes it the store whenever the file now
// holds it: on success, and on ErrUnsynced, so memory never disagrees with
// what a restart would read.
func (l *Links) commitLocked(next map[string]Link) error {
	err := l.write(next)
	if err == nil || errors.Is(err, ErrUnsynced) {
		l.links = next
	}
	return err
}

// All returns every link, sorted by name.
func (l *Links) All() []Link {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Link, 0, len(l.links))
	for _, k := range l.links {
		k.Allow = slices.Clone(k.Allow)
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (l *Links) copyLocked() map[string]Link {
	next := make(map[string]Link, len(l.links)+1)
	for n, k := range l.links {
		next[n] = k
	}
	return next
}

// write replaces the file with links: temp file in the same directory, fsync,
// rename, then fsync the directory so the rename itself survives a crash. A
// failed directory sync, the one step after the rename, wraps ErrUnsynced.
func (l *Links) write(links map[string]Link) error {
	f := linksFile{Links: make([]Link, 0, len(links))}
	for _, k := range links {
		f.Links = append(f.Links, k)
	}
	sort.Slice(f.Links, func(i, j int) bool { return f.Links[i].Name < f.Links[j].Name })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(l.path)
	tmp, err := os.CreateTemp(dir, filepath.Base(l.path)+".tmp-*") // created 0600
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, l.path); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := syncLinksDir(dir); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsynced, err)
	}
	return nil
}

// syncLinksDir is syncDir; a test swaps it to fail after the rename.
var syncLinksDir = syncDir

// syncDir fsyncs a directory. Windows cannot fsync a directory handle, so the
// error is tolerated there.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && runtime.GOOS != "windows" {
		return err
	}
	return nil
}
