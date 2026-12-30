package dbdoortest

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// Day is minute zero of every History.
var Day = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// Minute is m minutes and s seconds after Day.
func Minute(m, s int) time.Time {
	return Day.Add(time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
}

// History is a replica of a database that held k rows at its k-th upload.
// litestream writes and merges it, and only the times the files arrived are
// made up.
type History struct {
	Dir     string
	t       testing.TB
	src     string
	uploads []ltx.FileInfo // the k-th at k-1
	came    []time.Time    // when each arrived
}

// NewHistory makes one with no uploads yet.
func NewHistory(t testing.TB) *History {
	t.Helper()
	h := &History{t: t, Dir: t.TempDir(), src: filepath.Join(t.TempDir(), "source.db")}
	h.exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`)
	return h
}

func (h *History) exec(q string) {
	h.t.Helper()
	db, err := sql.Open("sqlite", h.src)
	if err != nil {
		h.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(h.t.Context(), q); err != nil {
		h.t.Fatal(err)
	}
}

// Upload adds n uploads of one row each, which arrive a minute apart from
// minute m on.
func (h *History) Upload(n, m int) {
	h.t.Helper()
	c := lsfile.NewReplicaClient(h.Dir)
	for i := range n {
		h.exec(`INSERT INTO t (body) VALUES (hex(randomblob(20)))`)
		Sync(h.t, h.src, h.Dir)
		var after ltx.TXID
		if len(h.uploads) > 0 {
			after = h.uploads[len(h.uploads)-1].MaxTXID
		}
		itr, err := c.LTXFiles(context.Background(), 0, after+1, false)
		if err != nil {
			h.t.Fatal(err)
		}
		if !itr.Next() {
			h.t.Fatal("a row made no upload")
		}
		f := *itr.Item()
		if itr.Next() {
			h.t.Fatal("a row made two uploads")
		}
		itr.Close()
		h.uploads, h.came = append(h.uploads, f), append(h.came, time.Time{})
		h.Late(len(h.uploads), Minute(m+i, 0))
	}
}

func (h *History) path(f ltx.FileInfo) string {
	return lsfile.NewReplicaClient(h.Dir).LTXFilePath(f.Level, f.MinTXID, f.MaxTXID)
}

// Late makes the k-th upload arrive at at.
func (h *History) Late(k int, at time.Time) {
	h.t.Helper()
	h.came[k-1] = at
	h.Copied(h.uploads[k-1], at)
}

// Copied dates f as a store does that f is copied to at at. It is no later
// change that way: RowsAt goes by when f first arrived.
func (h *History) Copied(f ltx.FileInfo, at time.Time) {
	h.t.Helper()
	if err := os.Chtimes(h.path(f), at, at); err != nil {
		h.t.Fatal(err)
	}
}

// Merge merges what the level under level holds into one file, which arrives
// at at.
func (h *History) Merge(level int, at time.Time) ltx.FileInfo {
	h.t.Helper()
	comp := litestream.NewCompactor(lsfile.NewReplicaClient(h.Dir), slog.New(slog.NewTextHandler(io.Discard, nil)))
	f, err := comp.Compact(context.Background(), level)
	if err != nil {
		h.t.Fatal(err)
	}
	h.Copied(*f, at)
	return *f
}

// Remove takes the from-th to the to-th upload away, as clean-up does once
// they are merged.
func (h *History) Remove(from, to int) {
	h.t.Helper()
	for _, f := range h.uploads[from-1 : to] {
		h.RemoveFile(f)
	}
}

// RemoveFile takes one file away.
func (h *History) RemoveFile(f ltx.FileInfo) {
	h.t.Helper()
	if err := os.Remove(h.path(f)); err != nil {
		h.t.Fatal(err)
	}
}

// RowsAt is how many rows had reached the replica before at, with every
// upload up to the last of them.
func (h *History) RowsAt(at time.Time) int {
	for k, came := range h.came {
		if !came.Before(at) {
			return k
		}
	}
	return len(h.came)
}

// RowsThrough is how many rows the transactions up to txid made.
func (h *History) RowsThrough(txid uint64) int {
	for k, f := range h.uploads {
		if uint64(f.MaxTXID) == txid {
			return k + 1
		}
	}
	h.t.Fatalf("transaction %d ends no upload", txid)
	return 0
}

// Moments is a replica that restores to earlier moments are tried on.
type Moments struct {
	Name string
	*History
	Of []Moment
}

// Moment is a restore to At. Rows is what it holds, None that there is
// nothing from so early, and Gap that it is refused. Short says that it may
// have stopped before changes that were there.
type Moment struct {
	At    time.Time
	Rows  int
	Short bool
}

const (
	None = 0
	Gap  = -1
)

// AllMoments is every replica here. Each has two hours of 12 uploads, at
// minutes 1 to 12 and 61 to 72, merged half a minute into the next hour.
// Clean-up then removes uploads that are merged.
func AllMoments(t testing.TB) []Moments {
	t.Helper()
	two := NewHistory(t)
	two.Upload(12, 1)
	first := two.Merge(1, Minute(60, 30))
	two.Upload(12, 61)
	second := two.Merge(1, Minute(120, 30))
	with := func(edit func(h *History)) *History {
		h := *two
		h.Dir, h.came = t.TempDir(), slices.Clone(two.came)
		if err := os.CopyFS(h.Dir, os.DirFS(two.Dir)); err != nil {
			t.Fatal(err)
		}
		h.Copied(first, Minute(60, 30))
		h.Copied(second, Minute(120, 30))
		for k, f := range h.uploads {
			h.Copied(f, h.came[k])
		}
		edit(&h)
		return &h
	}
	at := func(m, s, rows int) Moment { return Moment{At: Minute(m, s), Rows: rows} }
	short := func(m, s, rows int) Moment { return Moment{At: Minute(m, s), Rows: rows, Short: true} }
	return []Moments{
		{"merged, and every upload still there", with(func(*History) {}),
			[]Moment{at(1, 0, None), at(5, 30, 5), at(12, 1, 12), at(65, 30, 17), at(72, 1, 24), at(130, 0, 24)}},
		{"its last upload still there", with(func(h *History) {
			h.Remove(1, 23)
		}), []Moment{at(60, 0, None), short(71, 59, 12), short(72, 0, 12), at(72, 1, 24), at(100, 0, 24), at(130, 0, 24)}},
		{"no upload left", with(func(h *History) {
			h.Remove(1, 24)
		}), []Moment{at(60, 30, None), short(61, 0, 12), short(72, 1, 12), short(120, 30, 12), at(120, 31, 24)}},
		{"its first uploads gone", with(func(h *History) {
			h.Remove(1, 19)
		}), []Moment{short(67, 30, 12), at(70, 30, Gap), at(72, 0, Gap), at(72, 1, 24)}},
		{"an upload that arrived after the last", with(func(h *History) {
			h.Late(20, Minute(75, 0))
			h.Remove(1, 19)
			h.Remove(21, 23)
		}), []Moment{short(71, 0, 12), at(73, 0, Gap), at(75, 0, Gap), at(75, 1, 24)}},
		{"merged twice, by the last hour's merge", with(func(h *History) {
			h.Merge(2, Minute(360, 30))
			h.Remove(1, 24)
			h.RemoveFile(first)
		}), []Moment{at(120, 30, None), at(120, 31, 24), at(200, 0, 24), at(370, 0, 24)}},
		{"merged twice, by the last upload", with(func(h *History) {
			h.Merge(2, Minute(360, 30))
			h.Remove(1, 23)
			h.RemoveFile(first)
			h.RemoveFile(second)
		}), []Moment{at(72, 0, None), at(72, 1, 24), at(200, 0, 24)}},
		{"copied, in another order", with(func(h *History) {
			h.Remove(1, 23)
			h.Copied(second, Minute(500, 0))
			h.Copied(first, Minute(501, 0))
			h.Copied(h.uploads[23], Minute(502, 0))
		}), []Moment{at(200, 0, None), at(500, 30, None), at(501, 1, 24), at(503, 0, 24)}},
	}
}
