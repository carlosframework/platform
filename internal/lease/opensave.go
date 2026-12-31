package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Open saves (#457). A managed box's machine is ended by the console, and
// everything on its disk goes with it, so the box must be able to say which
// databases may hold changes that no replica has. A mark says so: written,
// durably, before anything that can write the database starts (protect), and
// removed only by a close that proved its last changes uploaded, or by a
// start given back with the files exactly as it found them.
//
// It is a file and not a count in memory because the cases that matter are
// the ones memory forgets: an abandoned checkpoint, a crash, an agent
// restarted by an update, a wake that failed before replication began. Like
// the clean records it lives in the agent's own directory, never beside the
// database, where the app could remove it.

// dirSetting is one of this process's record directories; "" is off.
type dirSetting struct {
	sync.Mutex
	dir string
}

func (d *dirSetting) set(dir string) {
	d.Lock()
	d.dir = dir
	d.Unlock()
}

func (d *dirSetting) get() string {
	d.Lock()
	defer d.Unlock()
	return d.dir
}

var openSaveDir dirSetting

// SetOpenSaveDir turns the marks on, kept in dir, created 0700. Only a
// managed box does: nobody ends any other box's machine on its word.
func SetOpenSaveDir(dir string) error {
	if dir == "" {
		return errors.New("lease: an empty open save directory")
	}
	// On before the directory is known to exist: with the marks asked for and
	// nowhere to keep them, every start fails (markOpenSave tries again).
	openSaveDir.set(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("lease: open save directory: %w", err)
	}
	return nil
}

// SetOpenSaveDirForTest keeps the marks in dir, "" for off, and returns the
// restore. Process-global, like SetShutdownSyncTimeoutForTest.
func SetOpenSaveDirForTest(dir string) (restore func()) {
	prev := openSaveDir.get()
	openSaveDir.set(dir)
	return func() { openSaveDir.set(prev) }
}

// OpenSave is one database that may hold changes no replica has.
type OpenSave struct {
	DBPath string    `json:"db"`
	Since  time.Time `json:"since"` // when the start that opened it began
}

// OpenSaves is every marked database. on is false where marks are off. An
// error, a mark that does not parse among them, means nobody knows.
func OpenSaves() (open []OpenSave, on bool, err error) {
	dir := openSaveDir.get()
	if dir == "" {
		return nil, false, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, true, err
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue // a mark not yet in place: its start has not happened
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // closed since the listing
		}
		var o OpenSave
		if err == nil {
			err = json.Unmarshal(raw, &o)
		}
		if err == nil && (o.DBPath == "" || o.Since.IsZero()) {
			err = errors.New("incomplete")
		}
		if err != nil {
			return nil, true, fmt.Errorf("lease: open save %s: %w", e.Name(), err)
		}
		open = append(open, o)
	}
	return open, true, nil
}

// markOpenSave marks dbPath and reports whether this call did: false with
// marks off, and for one already marked, which keeps its time.
func markOpenSave(dbPath string) (bool, error) {
	dir := openSaveDir.get()
	if dir == "" {
		return false, nil
	}
	path, err := pathRecord(dir, dbPath)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, putOpenSave(dir, path, OpenSave{DBPath: filepath.Clean(dbPath), Since: time.Now().UTC()})
}

func putOpenSave(dir, path string, o OpenSave) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return putWhole(dir, path, raw)
}

// CopyOpenSave gives the mark of the database at from, if it has one, to to
// as well, with its time: the files are about to be moved there. What comes
// to stand at from is another database, whose own clean close says nothing
// of the one moved away.
func CopyOpenSave(from, to string) error {
	dir := openSaveDir.get()
	if dir == "" {
		return nil
	}
	src, err := pathRecord(dir, from)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var o OpenSave
	if err := json.Unmarshal(raw, &o); err != nil {
		return fmt.Errorf("lease: open save of %s: %w", from, err)
	}
	dst, err := pathRecord(dir, to)
	if err != nil {
		return err
	}
	o.DBPath = filepath.Clean(to)
	return putOpenSave(dir, dst, o)
}

// keepsOpenSaves is whether this agent keeps marks: only a managed box's does.
func keepsOpenSaves() bool { return openSaveDir.get() != "" }

// clearOpenSave removes dbPath's mark. A failure keeps the mark, which is
// the safe way to be wrong.
func clearOpenSave(dbPath string) error {
	dir := openSaveDir.get()
	if dir == "" {
		return nil
	}
	closeWriteHook("mark")
	path, err := pathRecord(dir, dbPath)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil // a mark a crash brings back is only a question too many
}

// fileState is a database's files as their inodes stand. Comparable. The
// change time is the kernel's own: no write leaves it alone, and nothing an
// app can do sets it.
type fileState struct{ db, wal fileStat }

type fileStat struct {
	ino    uint64 // 0: no file
	size   int64
	change int64
}

// changeTick is comfortably more than the clock tick change times are taken
// from. Files changed within one of being looked at could be written again
// and look the same.
const changeTick = 50 * time.Millisecond

// filesNow reads dbPath's fileState. ok is false when a file cannot be looked
// at, has just changed, or stands on a system with no change time.
func filesNow(dbPath string) (s fileState, ok bool) {
	stat := func(path string) (fileStat, bool) {
		fi, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return fileStat{}, true
		}
		if err != nil {
			return fileStat{}, false
		}
		f, ok := inodeOf(fi)
		return f, ok && time.Since(time.Unix(0, f.change)) > changeTick
	}
	var dok, wok bool
	s.db, dok = stat(dbPath)
	s.wal, wok = stat(dbPath + "-wal")
	return s, dok && wok
}
