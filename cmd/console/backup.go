package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/consolebackup"
)

// The console's own database, copied to the deployment bucket as it changes
// (internal/consolebackup) with CONSOLE_DB_BACKUP=on, and `console restore`,
// which puts it back.

// parseBackup reads CONSOLE_DB_BACKUP. Unset is off. A value it does not
// know, or a console with no bucket to copy to, stops the boot: an operator
// who asked for a copy must not run without one unknowingly.
func parseBackup(v, bucket string) (on bool, err error) {
	switch strings.TrimSpace(v) {
	case "", "off":
		return false, nil
	case "on":
		if bucket == "" {
			return false, errors.New("CONSOLE_DB_BACKUP is on, which needs CARLOS_DEPLOYMENT_BUCKET")
		}
		return true, nil
	}
	return false, fmt.Errorf("CONSOLE_DB_BACKUP is %q (use on or off)", v)
}

func backupConfig(db string) consolebackup.Config {
	return consolebackup.Config{DB: db, Bucket: strings.TrimSpace(os.Getenv("CARLOS_DEPLOYMENT_BUCKET")),
		Region: strings.TrimSpace(os.Getenv("AWS_REGION")), Logf: log.Printf}
}

// consoleBackup is the copier of the database at db, not started yet, and
// its state in cfg; nil when CONSOLE_DB_BACKUP is off.
func consoleBackup(db string, cfg *console.Config) *consolebackup.Runner {
	c := backupConfig(db)
	on, err := parseBackup(os.Getenv("CONSOLE_DB_BACKUP"), c.Bucket)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	if !on {
		return nil
	}
	c.Store = cfg.Releases
	r := consolebackup.New(c)
	cfg.DatabaseBackup = r.Status
	return r
}

// restoreOptions reads `console restore`'s flags. -if-missing, -check and
// -adopt are different jobs, so it takes one at most, and -at only where a
// copy is chosen by hand.
func restoreOptions(args []string, now time.Time) (consolebackup.RestoreOptions, error) {
	var opt consolebackup.RestoreOptions
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	at := fs.String("at", "", "put the database back as it was at this time or a little before, such as 2026-12-23T14:00:00Z")
	fs.BoolVar(&opt.IfMissing, "if-missing", false, "do nothing when the database is already here, or the bucket holds no copy")
	fs.BoolVar(&opt.Check, "check", false, "test that the copy restores, and change nothing")
	fs.BoolVar(&opt.Adopt, "adopt", false, "keep the database that is here, and make it the one the bucket copies")
	if err := fs.Parse(args); err != nil {
		return opt, err
	}
	if fs.NArg() > 0 {
		return opt, fmt.Errorf("restore takes no argument %q", fs.Arg(0))
	}
	jobs := 0
	for _, on := range []bool{opt.IfMissing, opt.Check, opt.Adopt} {
		if on {
			jobs++
		}
	}
	if jobs > 1 {
		return opt, errors.New("use one of -if-missing, -check and -adopt")
	}
	if *at == "" {
		return opt, nil
	}
	if opt.IfMissing || opt.Adopt {
		return opt, errors.New("-at goes with a plain restore or -check")
	}
	t, err := time.Parse(time.RFC3339, *at)
	if err != nil {
		return opt, fmt.Errorf("-at %q is not a time like 2026-12-23T14:00:00Z", *at)
	}
	if t.After(now) {
		return opt, fmt.Errorf("-at %s is in the future", *at)
	}
	opt.At = t
	return opt, nil
}

const (
	msgRestoreRunning = "a restore of the console database is running. Try again when it is done"
	msgDatabaseInUse  = "console restore: another console command is using the database. Try again when it is done"
)

// runRestore is `console restore`. It holds the serve lock, so the console is
// stopped and cannot start under it; -check changes nothing and needs none.
func runRestore(args []string) {
	opt, err := restoreOptions(args, time.Now())
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		log.Fatalf("console restore: %v", err)
	}
	opt.Out = os.Stdout
	db := envOr("CONSOLE_DB", "/data/console/console.db")
	cfg := backupConfig(db)
	if cfg.Bucket == "" {
		log.Fatal("console restore: set CARLOS_DEPLOYMENT_BUCKET, the bucket that holds the copy")
	}
	if user := otherOwner(filepath.Dir(db)); user != "" {
		log.Fatalf("console restore: run this as %s, who owns %s. The console can't open files that root makes there", user, filepath.Dir(db))
	}
	cfg.Store = openStore(nil)
	if !opt.Check {
		lock, err := takeServeLock(db)
		if errors.Is(err, errServeLockHeld) {
			log.Fatal(msgConsoleRunning)
		}
		if err != nil {
			log.Fatalf("console restore: take the serve lock: %v", err)
		}
		defer lock.Close()
		alone, err := takeDirLock(db, true)
		if errors.Is(err, errServeLockHeld) {
			log.Fatal(msgDatabaseInUse)
		}
		if err != nil {
			log.Fatalf("console restore: lock %s: %v", filepath.Dir(db), err)
		}
		defer alone.Close()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := consolebackup.Restore(ctx, cfg, opt); err != nil {
		log.Fatalf("console restore: %v", err)
	}
}
