// Package consolebackup copies the console's own database to the deployment
// bucket while the console runs, and puts it back (discussion 2130). The
// copying is internal/lease's, the replicator every sleeping app uses.
//
// What this package adds is ownership. A new console on a new host starts
// with an empty database, and copying that over the last good copy would lose
// the deployment. So nothing is ever copied over anything:
//
//   - Every start of the copying, and every restore, writes under a new id, a
//     whole image first. Nothing else ever writes there. Whoever writes when
//     it should not (a server that comes back after it was replaced, or its
//     clone) reaches its own copy only.
//   - owner.json names every id there is: the current one, the ones before it
//     and the one being made, which it names before anything is written there.
//     So copies without an owner.json mean that it was lost, and none is left
//     that nobody deletes.
//   - An id becomes the current one once its image is whole, and only if
//     owner.json is as it was when the id was named. Any other write in
//     between ends it. So of two that would take over one fails.
//   - Whoever takes over holds the lock of the copy it takes over from until
//     it has. So that copy is at its end, and what it holds is known.
//   - The database holds the id it is copied under in a table of its own, the
//     mark. Inside it, so an empty database never has one, whatever files lie
//     beside it. A console takes over only from the id its mark names.
//   - A database that lacks changes its copy has, on a disk put back from a
//     snapshot say, is not copied, however often its start was cut off (agree).
//   - The copies before the current one are deleted a week after they ended.
package consolebackup

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/superfly/ltx"
	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/release"
)

// Prefix is where the copy lives in the deployment bucket.
const Prefix = "control/console-db"

const ownerKey = Prefix + "/owner.json"

// MarkTable holds the mark: one row, the owner this database answers to.
const MarkTable = "console_backup"

// idPrefix is where the copy of the database called id lives, with its lock.
func idPrefix(id string) string { return Prefix + "/" + id }

// owner is owner.json.
type owner struct {
	ID    string    `json:"id"`    // "" until the first copy is whole
	Since time.Time `json:"since"` // when ID became the current one
	Host  string    `json:"host,omitempty"`
	// Seq goes up in the database and then here, every tickEvery. At is when.
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Next string    `json:"next,omitempty"` // the one being made
	Past []past    `json:"past,omitempty"` // the ones before ID, oldest first
}

// past is an id that was the current one from Since until Until, or, with
// Cut, one that ended before it was.
type past struct {
	ID    string    `json:"id"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Cut   bool      `json:"cut,omitempty"`
}

// mark is what the database says of its copy: it is copied under ID, which
// takes over from Prev.
type mark struct {
	ID   string
	Prev string
	Pos  ltx.TXID // the last change in Prev's copy, all of which are here
	Seq  int64
	At   time.Time
}

func newID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

// end is o with no id being made. The one that was can never become the
// current one now: that needs owner.json as it was. Times a clock that was
// wrong left in the future are now, or nothing would find or delete a copy.
func (o owner) end(now time.Time) owner {
	sane := func(t time.Time) time.Time {
		if t.After(now.Add(time.Minute)) {
			return now
		}
		return t
	}
	o.Since, o.Past = sane(o.Since), slices.Clone(o.Past)
	for i, p := range o.Past {
		o.Past[i].Since, o.Past[i].Until = sane(p.Since), sane(p.Until)
	}
	if o.Next != "" {
		o.Past = append(o.Past, past{ID: o.Next, Since: now, Until: now, Cut: true})
		o.Next = ""
	}
	return o
}

// publish is o with the id being made as the current one.
//
// The bucket's times are whole seconds, and a restore to one excludes it. So
// a copy that takes over is the current one from two seconds on: the last
// change of the one before it, made by now, has a second that finds it.
func (o owner) publish(now time.Time, seq int64) owner {
	now = now.UTC().Truncate(time.Second)
	n := owner{ID: o.Next, Since: now, Seq: seq, At: now, Past: slices.Clone(o.Past)}
	n.Host, _ = os.Hostname()
	if o.ID != "" {
		if o.Since.After(now) { // it took over within these two seconds
			n.Since = o.Since
		}
		n.Since = n.Since.Add(2 * time.Second)
		n.Past = append(n.Past, past{ID: o.ID, Since: o.Since, Until: n.Since})
	}
	return n
}

// lost is whether there are copies and none is the current one, which is an
// adoption cut off after owner.json was lost.
func (o owner) lost() bool {
	return o.ID == "" && slices.ContainsFunc(o.Past, func(p past) bool { return !p.Cut })
}

// current is the id that was the current one at at, and then the ones before
// it, for when the clocks of the console and the bucket differ and it holds
// nothing from then yet. For the zero time it is the current one alone, which
// always holds a whole image.
func (o owner) current(at time.Time) (ids []string) {
	if at.IsZero() {
		return []string{o.ID}
	}
	if !o.Since.After(at) {
		ids = append(ids, o.ID)
	}
	for _, p := range slices.Backward(o.Past) {
		if !p.Cut && !p.Since.After(at) {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

var idRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// decodeOwner refuses an id that is not one: each is part of a place that is
// written, and in the end deleted.
func decodeOwner(raw []byte) (owner, error) {
	var o owner
	if err := json.Unmarshal(raw, &o); err != nil {
		return owner{}, err
	}
	var ids []string
	if o.ID != "" || o.Next == "" {
		ids = append(ids, o.ID)
	}
	if o.Next != "" {
		ids = append(ids, o.Next)
	}
	for _, p := range o.Past {
		if p.Until.IsZero() {
			return owner{}, fmt.Errorf("it does not say when %q ended", p.ID)
		}
		ids = append(ids, p.ID)
	}
	for i, id := range ids {
		if !idRE.MatchString(id) || slices.Contains(ids[:i], id) {
			return owner{}, fmt.Errorf("it names a bad id %q", id)
		}
	}
	return o, nil
}

// readOwner reads the bucket's owner; found is false when there is none.
func readOwner(ctx context.Context, st release.Store) (o owner, etag string, found bool, err error) {
	raw, etag, err := st.Get(ctx, ownerKey)
	if errors.Is(err, os.ErrNotExist) {
		return owner{}, "", false, nil
	}
	if err != nil {
		return owner{}, "", false, fmt.Errorf("read %s: %w", ownerKey, err)
	}
	if o, err = decodeOwner(raw); err != nil {
		return owner{}, "", false, fmt.Errorf("read %s: %w", ownerKey, err)
	}
	return o, etag, true, nil
}

// putOwner writes the bucket's owner, over etag or, with "", create-only. A
// write whose answer was lost is retried by the store and then conflicts with
// itself, so a conflict with o already there is done. It answers the new ETag.
func putOwner(ctx context.Context, st release.Store, o owner, etag string) (string, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	put, err := st.Put(ctx, ownerKey, raw, etag)
	if errors.Is(err, release.ErrCASConflict) {
		if there, now, rerr := st.Get(ctx, ownerKey); rerr == nil && bytes.Equal(there, raw) {
			return now, nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("write %s: %w", ownerKey, err)
	}
	return put, nil
}

// openDB opens an existing database file and never makes one.
func openDB(ctx context.Context, path, mode string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate&mode="+mode)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return db, nil
}

// readMark is the mark in the database at path, zero when it has none.
func readMark(ctx context.Context, path string) (m mark, err error) {
	db, err := openDB(ctx, path, "ro")
	if err != nil {
		return mark{}, err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", MarkTable).Scan(&n); err != nil || n == 0 {
		return mark{}, err
	}
	var at int64
	err = db.QueryRowContext(ctx, "SELECT id, prev, pos, seq, at FROM "+MarkTable).Scan(&m.ID, &m.Prev, &m.Pos, &m.Seq, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return mark{}, nil
	}
	m.At = time.Unix(at, 0).UTC()
	return m, err
}

// writeMark makes m the mark of the database at path. It is committed before
// anything is written to the bucket that it speaks of.
func writeMark(ctx context.Context, path string, m mark) error {
	db, err := openDB(ctx, path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS " + MarkTable + " (id TEXT NOT NULL, prev TEXT NOT NULL, pos INTEGER NOT NULL, seq INTEGER NOT NULL, at INTEGER NOT NULL)",
		"DELETE FROM " + MarkTable,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+MarkTable+" (id, prev, pos, seq, at) VALUES (?, ?, ?, ?, ?)",
		m.ID, m.Prev, int64(m.Pos), m.Seq, m.At.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// seal folds the log of the database at path into its one file and syncs it,
// so that renaming the file moves the whole database.
func seal(ctx context.Context, path string) error {
	db, err := openDB(ctx, path, "rw")
	if err != nil {
		return err
	}
	var mode string
	err = db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode)
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if mode != "delete" {
		return fmt.Errorf("%s kept its log (journal mode %s)", path, mode)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return ignoreDirSync(d.Sync())
}
