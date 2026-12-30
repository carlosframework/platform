package consolebackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// ErrNoCopy is a bucket that holds no copy, or none from the time asked for.
var ErrNoCopy = errors.New("the bucket holds no copy of the console database")

// RestoreOptions choose what Restore does. The zero value puts the newest
// copy back.
type RestoreOptions struct {
	At        time.Time // the database as it was then
	IfMissing bool      // do nothing when the database exists, or no copy does
	Check     bool      // fetch and check the copy, change nothing
	Adopt     bool      // keep this database, and make the copy its own
	Out       io.Writer

	lockWait, lockPoll time.Duration // tests shorten them
}

// Restore puts the copy back in place of cfg.DB, whose console is stopped
// (the caller holds the serve lock). The database that was there is moved
// aside, never deleted.
//
// The order is what makes a crash safe: the copy is fetched, checked, marked
// and copied under a new id, that becomes the current one, and the database
// moves in last. A crash before that leaves the old database or none, and
// neither names the new id, so a console started then is refused and this can
// run again.
func Restore(ctx context.Context, cfg Config, opt RestoreOptions) error {
	cfg.defaults()
	if opt.Out == nil {
		opt.Out = io.Discard
	}
	if opt.lockWait == 0 {
		opt.lockWait = lease.LeaseTTL + 5*time.Minute
	}
	if opt.lockPoll == 0 {
		opt.lockPoll = 10 * time.Second
	}
	exists, err := fileExists(cfg.DB)
	if err != nil {
		return err
	}
	if opt.IfMissing && exists {
		fmt.Fprintf(opt.Out, "%s is already here. Nothing to restore.\n", cfg.DB)
		return nil
	}
	if opt.Adopt && !exists {
		return fmt.Errorf("there is no database at %s to adopt", cfg.DB)
	}
	o, _, found, err := readOwner(ctx, cfg.Store)
	if err != nil {
		return err
	}
	if o.ID == "" && !opt.Adopt {
		if lost, err := noOwner(ctx, cfg, o, found); err != nil {
			return err
		} else if lost {
			return fmt.Errorf("the bucket holds copies under %s/, but %s is missing. Put back its newest version from the bucket, then run this again", Prefix, ownerKey)
		}
		return noCopy(opt, ErrNoCopy)
	}
	if opt.Check {
		dir, _, short, err := fetch(ctx, cfg, o, opt.At)
		if err != nil {
			return err
		}
		fmt.Fprintln(opt.Out, "The copy restores and passes SQLite's integrity check. Nothing was changed.")
		sayShort(opt, short)
		return os.RemoveAll(dir)
	}
	// The lock is for people, not for safety: with it, a console that is still
	// running is noticed before its copy stops being the current one.
	var held *lease.Held
	if o.ID != "" {
		if held, err = takeLock(ctx, cfg, opt, idPrefix(o.ID)); err != nil {
			return err
		}
	}
	pctx, done := context.WithTimeout(ctx, startLimit)
	err = put(pctx, cfg, opt, held, o)
	done()
	if held != nil {
		unlock(ctx, held)
	}
	return noCopy(opt, err)
}

// noCopy is err, or nothing to do for -if-missing when err is that there is
// no copy.
func noCopy(opt RestoreOptions, err error) error {
	if opt.IfMissing && errors.Is(err, ErrNoCopy) {
		fmt.Fprintln(opt.Out, "The bucket holds no copy of the console database. Nothing to restore.")
		return nil
	}
	return err
}

// afterRestore is what a restored database needs that the copy does not hold.
const afterRestore = `alert-connectors.key is not in the copy. On a new server, enter each Slack and webhook connector again on the Alerts page.
If this deployment uses platform inference, start the console, then run: carlos inference authority recover
`

// takeLock takes the copy's lock. One left by a host that died frees itself
// within lease.LeaseTTL, so it waits, and says so once.
func takeLock(ctx context.Context, cfg Config, opt RestoreOptions, prefix string) (*lease.Held, error) {
	deadline := time.Now().Add(opt.lockWait)
	for said := false; ; {
		held, err := lease.Acquire(ctx, cfg.Bucket, prefix, cfg.Region)
		var other *lease.HeldError
		if !errors.As(err, &other) {
			return held, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another console is still copying its database to this bucket. Stop it first: %w", err)
		}
		if !said {
			said = true
			fmt.Fprintf(opt.Out, "Another console holds the copy until %s. If that server is gone, this carries on by itself then.\n",
				other.ExpiresAt.UTC().Format(time.RFC3339))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(opt.lockPoll):
		}
	}
}

// put does the restore, or the adoption. saw is the owner whose lock is held,
// zero when the bucket had none.
func put(ctx context.Context, cfg Config, opt RestoreOptions, held *lease.Held, saw owner) error {
	// Written back only as read here: whoever changed it since is found out.
	old, etag, _, err := readOwner(ctx, cfg.Store)
	if err != nil {
		return err
	}
	if old.ID != saw.ID {
		return fmt.Errorf("lost the copy's lock, and nothing was changed: %w", errTaken)
	}
	// Asked again: the wait for the lock can be long.
	exists, err := fileExists(cfg.DB)
	if err != nil {
		return err
	}
	if opt.IfMissing && exists {
		fmt.Fprintf(opt.Out, "%s is already here. Nothing to restore.\n", cfg.DB)
		return nil
	}
	target, short := cfg.DB, false
	if opt.Adopt {
		if err := checkConsoleDB(ctx, cfg.DB); err != nil {
			return fmt.Errorf("%s was not adopted, and the copy was left alone: %w", cfg.DB, err)
		}
	} else {
		dir, file, stops, err := fetch(ctx, cfg, old, opt.At)
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		target, short = file, stops
	}
	was, err := readMark(ctx, target)
	if err != nil {
		return err
	}
	o, etag, err := take(ctx, cfg, old, etag)
	if err != nil {
		return err
	}
	cfg.step("named")
	if opt.Adopt {
		// Before the database is one that may be copied: they can hold
		// another's changes, not sent yet.
		if err := dropRecords(cfg.DB); err != nil {
			return err
		}
		cfg.step("dropped")
	}
	// Not copied yet itself, and next in line after the image of it.
	m := mark{Prev: o.Next, Seq: max(old.Seq, was.Seq) + 1, At: cfg.Now()}
	if err := writeMark(ctx, target, m); err != nil {
		return err
	}
	if err := image(ctx, cfg, target, o.Next); err != nil {
		return err
	}
	if m.Pos, err = copyEnd(ctx, cfg, o.Next); err != nil {
		return err
	}
	if err := writeMark(ctx, target, m); err != nil {
		return err
	}
	if !opt.Adopt {
		if err := seal(ctx, target); err != nil {
			return err
		}
	}
	cfg.step("marked")
	if held != nil {
		if err := held.Err(); err != nil {
			return fmt.Errorf("lost the copy's lock, and nothing was changed: %w", err)
		}
	}
	if _, err := putOwner(ctx, cfg.Store, o.publish(cfg.Now(), m.Seq), etag); err != nil {
		return err
	}
	cfg.step("published")
	if opt.Adopt {
		if old.ID != "" {
			fmt.Fprintf(opt.Out, "The copy from %s now belongs to this database. For 7 days you can still get the older one back with -at.\n", nameOr(old.Host, "an unnamed server"))
		} else {
			fmt.Fprintln(opt.Out, "The copy now belongs to this database.")
		}
		return nil
	}
	aside, err := install(cfg, target)
	if aside != "" {
		fmt.Fprintf(opt.Out, "The database that was here is now %s\n", aside)
	}
	if err != nil {
		return err
	}
	when := "as of the last change copied"
	if !opt.At.IsZero() {
		when = "as it was at " + opt.At.UTC().Format(time.RFC3339) + " or a little before"
	}
	fmt.Fprintf(opt.Out, "Restored %s, %s.\n", cfg.DB, when)
	if !was.At.IsZero() {
		fmt.Fprintf(opt.Out, "It holds every change up to %s.\n", was.At.Format(time.RFC3339))
	}
	sayShort(opt, short)
	fmt.Fprint(opt.Out, afterRestore)
	return nil
}

// image puts a whole image of the database at path under id.
func image(ctx context.Context, cfg Config, path, id string) error {
	held, err := lease.Acquire(ctx, cfg.Bucket, idPrefix(id), cfg.Region)
	if err != nil {
		return err
	}
	_, err = held.Checkpoint(ctx, path)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(err, held.Release(rctx))
}

// checkConsoleDB is whether the database at path is whole and a console's.
func checkConsoleDB(ctx context.Context, path string) error {
	if err := lease.CheckDBContext(ctx, path); err != nil {
		return err
	}
	db, err := openDB(ctx, path, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "SELECT a.id, a.sqid, a.name, a.created_at, m.account_id, m.address, m.role, m.added_at FROM accounts a, memberships m LIMIT 0"); err != nil {
		return fmt.Errorf("it is not a console database: %w", err)
	}
	return nil
}

// dropRecords deletes the records of the database that was at db.
func dropRecords(db string) error {
	if err := os.RemoveAll(recordsDir(db)); err != nil {
		return err
	}
	return syncDir(filepath.Dir(db))
}

// recordsDir is where the replicator keeps what it has read of the database
// at db and may not have sent yet. It is about that database alone: left
// beside another, it would be sent as that one's history.
func recordsDir(db string) string {
	return filepath.Join(filepath.Dir(db), ".activator-"+filepath.Base(db)+"-litestream")
}

// install moves file, one sealed database, to cfg.DB and answers where the
// database that was there is now, "" when there was none.
//
// The old database and its logs get their second names before they lose their
// first, so no crash separates them. The database's own name goes first: a
// crash after that leaves none, and the next restore clears the rest. The new
// one is linked, not renamed, so it can never replace a database. (The caller
// keeps every console command that could make one out, runRestore.)
func install(cfg Config, file string) (aside string, err error) {
	dir := filepath.Dir(cfg.DB)
	name := cfg.DB + ".before-restore-" + cfg.Now().UTC().Format("20060102T150405Z")
	for _, suffix := range []string{"", "-wal", "-journal"} {
		err := os.Link(cfg.DB+suffix, name+suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil && !sameFile(cfg.DB+suffix, name+suffix) { // kept by a run cut off this very second
			return "", fmt.Errorf("keep the database that is here: %w", err)
		}
		if suffix == "" {
			aside = name
		}
	}
	if err := syncDir(dir); err != nil {
		return "", err
	}
	cfg.step("kept")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Remove(cfg.DB + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return aside, err
		}
	}
	if err := dropRecords(cfg.DB); err != nil {
		return aside, err
	}
	cfg.step("cleared")
	if err := os.Link(file, cfg.DB); err != nil {
		return aside, fmt.Errorf("put the copy in place: %w. Run this again", err)
	}
	return aside, syncDir(dir)
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// sayShort is the remark on a copy that may leave out changes from before the
// time asked for (lease.Moment).
func sayShort(opt RestoreOptions, short bool) {
	if short {
		fmt.Fprintf(opt.Out, "Some changes made before %s may be missing: the copy no longer has a time for each of them.\n", opt.At.UTC().Format(time.RFC3339))
	}
}

// fetch downloads o's copy, or the one that was current at at, into a new
// directory beside the database, on the same disk so it can be linked into
// place, and checks it.
func fetch(ctx context.Context, cfg Config, o owner, at time.Time) (dir, file string, short bool, err error) {
	parent := filepath.Dir(cfg.DB)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", "", false, err
	}
	made, err := os.MkdirTemp(parent, ".console-restore-")
	if err != nil {
		return "", "", false, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(made)
		}
	}()
	file = filepath.Join(made, "console.db")
	ok := false
	for i, id := range o.current(at) {
		if ok, short, err = lease.RestoreAt(ctx, file, cfg.Bucket, idPrefix(id), cfg.Region, at); err != nil {
			return "", "", false, err
		} else if ok {
			// An older copy answers for one that no longer reaches back to at.
			short = short || i > 0 && !at.IsZero()
			break
		}
	}
	if !ok {
		if at.IsZero() {
			return "", "", false, ErrNoCopy
		}
		return "", "", false, fmt.Errorf("%w from %s or before", ErrNoCopy, at.UTC().Format(time.RFC3339))
	}
	if err := lease.CheckDBContext(ctx, file); err != nil {
		return "", "", false, fmt.Errorf("the copy is damaged, and nothing was changed: %w", err)
	}
	return made, file, short, nil
}

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
