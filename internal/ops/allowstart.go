package ops

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// `carlos ops allow-start` is for an instance whose start is refused because its
// backup looks like the work of two boxes (lease.ErrHiddenFiles), when it is not.
// It says what the backup's own files show, makes the database that a start would
// use and the one without the snapshot, and says who holds the lock. It only
// reads, and never says that a start is safe. What an operator does first is on
// the page (docs/refused-backup-runbook.md), and the rest is for the platform's
// engineers.

const allowStartUsage = `usage: carlos ops allow-start <host> [--dir <new directory>] [--copy <set-aside/folder>]

For an instance that was not started because its backup holds newer files
that a restore would leave out. It only reads: it prints the files, what they
show about which box wrote them, and who holds the instance's lock. That is not
an answer.

With --dir it also makes the databases to look at, each with its code: the
newest copy, and the newest without that snapshot or a later one. They hold the
instance's data. Delete the directory when you have looked.

With --copy it also says whether that copy of the backup is whole.

What to do next is in docs/refused-backup-runbook.md.
`

const callThem = "Nothing in the backup was changed. Call the platform's engineers, and keep everything: docs/refused-backup-runbook.md."

// allowStart is one run, with what it reads from the box named.
type allowStart struct {
	Root     bool // as effective uid 0, which run refuses
	Cfg      *activator.Config
	Out, Err io.Writer
	Free     func(dir string) (uint64, error)
	Check    func(ctx context.Context, db string) error
}

func runAllowStart(args []string) {
	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "allow-start: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := allowStart{Root: os.Geteuid() == 0, Cfg: cfg, Free: freeBytes, Check: lease.CheckDBContext, Out: os.Stdout, Err: os.Stderr}.run(ctx, args)
	stop()
	os.Exit(code)
}

// run returns the exit code: 0 when the start is not refused and nothing says
// STOP; 2 for a usage mistake; 1 for everything else.
func (r allowStart) run(ctx context.Context, args []string) int {
	host, dir, copied, err := parseAllowStart(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(r.Out, allowStartUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(r.Err, "allow-start: %v\n%s", err, allowStartUsage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(r.Err, "allow-start: %v\n", err)
		return 1
	}
	if r.Root {
		return fail(errors.New("refusing to run as root. Run it as the carlos user"))
	}
	if r.Cfg == nil {
		return fail(errors.New("CARLOS_HIBERNATE_BUCKET is not set, so this box has no data bucket configured"))
	}
	loc := activator.HibernatePrefix(r.Cfg.Prefix, host)
	replica, err := lease.ResolveReplica(ctx, r.Cfg.Bucket, loc, r.Cfg.Region)
	if err != nil {
		return fail(err)
	}
	if replica.Generation != replicagen.Root {
		return fail(fmt.Errorf("%s keeps its backup in storage generations, where no start is refused for this. carlos db pull and a restore to an earlier moment can be: call the platform's engineers", host))
	}
	// The lock first: an instance that stops meanwhile uploads before it lets go.
	lock, err := lease.ReadLock(ctx, r.Cfg.Bucket, loc, r.Cfg.Region)
	holds := whoHolds(lock, time.Now())
	if err != nil {
		holds = fmt.Sprintf("STOP: its lock can't be read: %v", err)
	}
	b, refused := lease.ReadRefusedStarts(ctx, replica.Client)
	if b == nil {
		return fail(errors.Join(refused, err))
	}
	if b.Empty && (err != nil || !lock.Absent) {
		fmt.Fprintf(r.Out, "%s (s3://%s/%s)\n%s\n", host, r.Cfg.Bucket, loc, holds)
		if last := lock.TakeBound(); last > 0 {
			fmt.Fprintf(r.Out, "its last clean stop was at %s\n", ltx.TXID(last))
		}
		fmt.Fprintf(r.Out, "STOP: there is no backup file there, only a lock.\n%s\n", callThem)
		return 1
	} else if b.Empty {
		return fail(fmt.Errorf("there is no backup at s3://%s/%s. Is that its name?", r.Cfg.Bucket, loc))
	}
	fmt.Fprintf(r.Out, "%s (s3://%s/%s)\n%s\n", host, r.Cfg.Bucket, loc, holds)
	exit := 0
	if err != nil {
		exit = 1
	}
	stop := func(format string, args ...any) {
		exit = 1
		fmt.Fprintf(r.Out, "STOP: "+format+"\n", args...)
	}
	if copied != "" {
		if n, more, err := b.CopyIsWhole(ctx, r.Cfg.Bucket, loc, copied, r.Cfg.Region); errors.Is(err, lease.ErrNotWhole) {
			stop("%v. A running instance may have uploaded since. If it isn't running, copy the whole backup again, under another new name.", err)
		} else if err != nil {
			stop("the copy wasn't checked: %v", err)
		} else {
			fmt.Fprintf(r.Out, "the copy is whole: %d files, by name and size. %s holds %d more that the backup doesn't have now\n", n, copied, more)
		}
	}
	if last, upload, short := b.Short(lock); short {
		stop("its last clean stop was at %s, and the newest upload is %s. Uploads are missing.", last, upload)
	} else if lock.HAOn() && last == 0 {
		fmt.Fprintln(r.Out, "its lock doesn't say where its last clean stop was, so uploads can be missing after the newest one: a start since then writes over that")
	}
	if f, upload, ahead, err := b.Ahead(ctx); err != nil {
		stop("it couldn't be asked whether uploads are missing: %v", err)
	} else if ahead {
		stop("%s goes further than the newest upload, %s. Uploads are missing, unless the instance is running and has still to make them.", fileName(f), upload)
	}
	if refused != nil {
		if !errors.Is(refused, lease.ErrNoRestorableBackup) {
			return fail(refused)
		}
		stop("this backup gives no database, or can't be judged: %v", refused)
		fmt.Fprintln(r.Out, callThem)
		return exit
	}
	if dir != "" {
		if err := r.makeDir(ctx, b, dir); err != nil {
			if !errors.Is(err, lease.ErrNoRestorableBackup) {
				return fail(err)
			}
			stop("this backup gives no database, or can't be judged: %v", err)
			fmt.Fprintln(r.Out, callThem)
			return exit
		}
	}
	made := true
	database := func(what, name string, make func(context.Context, string) error) error {
		file := filepath.Join(dir, name)
		if err := make(ctx, file); ctx.Err() != nil {
			return ctx.Err()
		} else if errors.Is(err, lease.ErrNoRestorableBackup) {
			return err
		} else if err != nil {
			stop("%s couldn't be made: %v", what, err)
			made = false
			return nil
		}
		code, err := lease.DatabaseCode(file)
		if err != nil {
			return err
		}
		fmt.Fprintf(r.Out, "%s: %s\ncode of that database: %s\n", what, file, code)
		if err := r.Check(ctx, file); ctx.Err() != nil {
			return ctx.Err()
		} else if lease.CheckSaysDamaged(err) {
			stop("that database is damaged, and no start would use it: %v", err)
		} else if err != nil {
			stop("that database couldn't be checked: %v", err)
		}
		return nil
	}
	unread := "It compared names, numbers and sizes, and didn't check what is inside the files. --dir reads the ones a start would use."
	if dir != "" {
		unread = "It read the files those databases are made of. The others were compared by name, number and size only."
	}
	if len(b.Starts) == 0 {
		if dir != "" {
			if err := database("what a start would use", "newest.db", b.Restore); err != nil {
				return fail(err)
			}
		}
		if !made {
			fmt.Fprintln(r.Out, callThem)
			return exit
		}
		fmt.Fprintf(r.Out, "A start from that folder leaves no newer file out. There is nothing to allow.\n%s\n", unread)
		return exit
	}
	for _, s := range b.Starts {
		which := "a start"
		if s.First {
			which = "the first start in storage generations"
		}
		fmt.Fprintf(r.Out, "%s would use the snapshot %s, made %s, end at %s,\n", which, fileName(s.Why.Base), stamp(s.Why.BaseMade), s.To)
		fmt.Fprintf(r.Out, "and leave out %d files made after that snapshot, the newest at %s:\n", len(s.LeftOut), stamp(s.Why.FileMade))
		for _, f := range s.LeftOut {
			fmt.Fprintf(r.Out, "  %s\n", fileName(f))
		}
		fmt.Fprintln(r.Out, "what the files show:")
		for _, f := range s.Found {
			fmt.Fprintf(r.Out, "  %s\n", f)
		}
		fmt.Fprintf(r.Out, "that snapshot in the backup's folder: %04x/%s\n", s.Why.Base.Level, ltx.FormatFilename(s.Why.Base.MinTXID, s.Why.Base.MaxTXID))
	}
	if dir != "" {
		if err := database("the newest copy", "newest.db", b.Restore); err != nil {
			return fail(err)
		}
		if err := database("the newest without that snapshot or a later one", "without-the-snapshot.db", b.RestoreWithout); err != nil {
			if !errors.Is(err, lease.ErrNoRestorableBackup) {
				return fail(err)
			}
			stop("there is no database to start from without the snapshot: %v", err)
		}
	}
	if made {
		fmt.Fprintln(r.Out, unread)
	}
	fmt.Fprintln(r.Out, "None of this says that it is safe to start, also when the two databases are the same: a file that was replaced, or never arrived, doesn't show.")
	fmt.Fprintln(r.Out, callThem)
	return 1
}

// whoHolds says who holds an instance's lock, and until when.
func whoHolds(v hafresh.View, now time.Time) string {
	m := v.Lock.Release
	switch {
	case v.Absent:
		return "nobody holds its lock"
	case len(v.Unknown) > 0:
		return "a newer release wrote its lock, so this one can't say who holds it"
	case m == nil && now.Before(v.Lock.ExpiresAt):
		return fmt.Sprintf("%s holds its lock until %s, and extends it for as long as it runs the instance", v.Lock.Owner, stamp(v.Lock.ExpiresAt))
	case m == nil:
		return fmt.Sprintf("%s held its lock until %s and never let go of it", v.Lock.Owner, stamp(v.Lock.ExpiresAt))
	case now.Before(hafresh.MarkerOpensAt(*m, lease.LeaseTTL)):
		return fmt.Sprintf("box %s let go of its lock, and a write of its own can still arrive until %s", m.Box, stamp(hafresh.MarkerOpensAt(*m, lease.LeaseTTL)))
	}
	return fmt.Sprintf("nobody holds its lock. Box %s let go of it at %s", m.Box, stamp(m.At))
}

// makeDir makes the new directory at dir, for the operator alone, if the disk
// has room for what goes in it.
func (r allowStart) makeDir(ctx context.Context, b *lease.RefusedBackup, dir string) error {
	need, err := b.Room(ctx)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if free, err := r.Free(dir); err != nil || free < need {
		return errors.Join(fmt.Errorf("the databases need %d bytes and there are %d free: %w", need, free, cmp.Or(err, error(syscall.ENOSPC))), os.Remove(dir))
	}
	return nil
}

func fileName(f ltx.FileInfo) string {
	return fmt.Sprintf("%s-%s (level %d, %d bytes, stored %s)", f.MinTXID, f.MaxTXID, f.Level, f.Size, stamp(f.CreatedAt))
}

func parseAllowStart(args []string) (host, dir, copied string, err error) {
	fs := flag.NewFlagSet("ops allow-start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&dir, "dir", "", "")
	fs.StringVar(&copied, "copy", "", "")
	for {
		if err := fs.Parse(args); err != nil {
			return "", "", "", err
		}
		if fs.NArg() == 0 {
			break
		}
		if host != "" {
			return "", "", "", fmt.Errorf("one host at a time, got %q and %q", host, fs.Arg(0))
		}
		host, args = fs.Arg(0), fs.Args()[1:]
	}
	if host == "" {
		return "", "", "", errors.New("name the host")
	}
	return host, dir, copied, nil
}
