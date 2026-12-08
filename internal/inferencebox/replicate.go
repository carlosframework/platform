package inferencebox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ops"
)

// ReplicateDeps are Replicate's seams. Production: os.Getenv, os.Geteuid,
// ops.LitestreamVersionOutput, Confirmed on DBPath, a 10 s ticker,
// $RUNTIME_DIRECTORY, syscall.Exec and the journal.
type ReplicateDeps struct {
	Getenv     func(string) string
	Euid       int
	Version    func(bin string) string
	Confirmed  func() (bool, error)
	Tick       <-chan time.Time // 10 s in production
	RuntimeDir string           // $RUNTIME_DIRECTORY
	Exec       func(argv0 string, argv, envv []string) error
	Logf       func(string, ...any)
}

// errNoRuntimeDir is a replicator started without RuntimeDirectory= (the
// unit sets it; this is a broken unit, not an operator's mistake).
var errNoRuntimeDir = errors.New("inference box: RUNTIME_DIRECTORY is not set; the replicator unit sets it with RuntimeDirectory=")

// boxError is an approved refusal that keeps its cause for errors.Is.
type boxError struct {
	msg   string
	cause error
}

func (e *boxError) Error() string { return e.msg }
func (e *boxError) Unwrap() error { return e.cause }

// refusef is the approved format filled with args; cause stays reachable.
func refusef(cause error, format string, args ...any) error {
	return &boxError{msg: fmt.Sprintf(format, args...), cause: cause}
}

// Replicate is `carlos inference replicate`, the replicator unit's
// ExecStart (D1). It reads the environment (ReadEnv refuses euid 0 and a
// box with no deployment store), refuses a litestream that would not
// restore a 0.5 replica, then waits until the database is confirmed:
// a database nobody confirmed is never replicated (R2). It checks at once
// and then once per Tick, logging the approved waiting line once. A
// Confirmed error is logged and waited on, never taken as a confirm
// (preflight F12). ctx ending while it waits, or while a Confirmed that
// answers true is running, returns nil with nothing written or exec'd.
// Once confirmed it writes ReplicaConfig, 0600, to
// <RuntimeDir>/litestream.yml and execs `litestream replicate -config
// <file>` with the current environment: litestream then owns the process
// and systemd supervises it.
//
// The version is checked before the wait, not after it, so a box on an
// old litestream fails at start, before anyone confirms, rather than
// after the confirm printout said the replicator ships within 10 s.
func Replicate(ctx context.Context, d ReplicateDeps) error {
	env, err := ReadEnv(d.Getenv, d.Euid)
	if err != nil {
		return err
	}
	if v := d.Version(LitestreamBin); !ops.SnapshotPolicySupported(v) {
		return refusef(nil, msgReplicateOldLitestrm, LitestreamBin, versionShown(v))
	}
	if d.RuntimeDir == "" {
		return errNoRuntimeDir
	}
	waiting := false
	for {
		ok, err := d.Confirmed()
		switch {
		case err != nil:
			d.Logf(msgReplicateConfirmError, err)
		case ok:
			// A stop that landed while Confirmed ran wins over its answer:
			// nothing written, nothing exec'd. ctx is checked again just
			// before the exec, so a cancelled Replicate never execs.
			if ctx.Err() != nil {
				return nil
			}
			cfg := filepath.Join(d.RuntimeDir, "litestream.yml")
			if err := writeConfig(cfg, ReplicaConfig(env)); err != nil {
				return fmt.Errorf("inference box: write %s: %w", cfg, err)
			}
			if ctx.Err() != nil {
				_ = os.Remove(cfg)
				return nil
			}
			argv := []string{LitestreamBin, "replicate", "-config", cfg}
			if err := d.Exec(LitestreamBin, argv, os.Environ()); err != nil {
				return fmt.Errorf("inference box: exec %s: %w", LitestreamBin, err)
			}
			return nil
		case !waiting:
			d.Logf(msgReplicateWaiting)
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil
		case _, open := <-d.Tick:
			if !open {
				return nil
			}
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// versionShown is `litestream version`'s first line, trimmed and made
// safe to print; nothing at all shows as "".
func versionShown(v string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(v), "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return `""`
	}
	return shown(line)
}

// FlushDeps are Flush's seams. Production: os.Getenv, os.Geteuid,
// Confirmed on DBPath, ReadWriteSeq, litestream run with its output,
// ops.CheckRestoredDB, a 2 s ticker, Tries 12, $RUNTIME_DIRECTORY and the
// journal; the leaf bounds ctx at 30 s.
type FlushDeps struct {
	Getenv    func(string) string
	Euid      int
	Confirmed func() (bool, error)
	WriteSeq  func(ctx context.Context, path string) (string, int64, error) // ReadWriteSeq
	Run       func(ctx context.Context, argv []string) ([]byte, error)
	// Check is the check Ensure runs on a restore (ops.CheckRestoredDB,
	// also when nil): a copy that would not restore is not shipped.
	Check      func(path string) error
	Tick       <-chan time.Time // 2 s in production
	Tries      int              // 12
	RuntimeDir string
	Logf       func(string, ...any)

	dbPath string // tests only; "" is DBPath
}

// Flush is `carlos inference replicate -flush`, the replicator unit's
// ExecStop (D10). systemd runs it while litestream still runs and after
// the gateway has stopped (the replicator is ordered Before= it), so the
// database's write_seq is final. It proves the replica holds that final
// state before the unit stops cleanly, which is what the documented
// restore procedure checks (Result=success) before it deletes anything.
//
// An unconfirmed database (absent or pending) was never replicated: the
// approved "nothing to ship" line and nil. A Confirmed error is the
// error (preflight F12), so the unit's Result is not success. Otherwise
// it reads the stopped database's marker and write_seq together, then up
// to Tries times, one Tick apart, until ctx ends, restores the replica to
// a fresh <StateDir>/.flush-<hex>.db and reads the copy's marker and
// write_seq. A copy with the same marker at or above the local write_seq
// that also passes Check, the check Ensure runs before it will use a
// restore, is shipped: the approved line, nil. A copy that fails Check
// fails its try with flush.check's text: the replica would not restore,
// so the procedure must delete nothing (Fable final P2-1). A copy with
// another marker is
// another history (an older database confirmed over, say) and never
// counts, whatever its write_seq (R3 P1-1). After the last try it returns
// the approved "replica behind" error naming both, or the last try's own
// error when that try produced no copy.
func Flush(ctx context.Context, d FlushDeps) error {
	env, err := ReadEnv(d.Getenv, d.Euid)
	if err != nil {
		return err
	}
	ok, err := d.Confirmed()
	if err != nil {
		return refusef(err, msgConfirmStateUnreadable, err)
	}
	if !ok {
		d.Logf(msgFlushNothing)
		return nil
	}
	if d.RuntimeDir == "" {
		return errNoRuntimeDir
	}
	path := d.dbPath
	if path == "" {
		path = DBPath
	}
	marker, local, err := d.WriteSeq(ctx, path)
	if err != nil {
		return err
	}
	cfg := filepath.Join(d.RuntimeDir, "flush.yml")
	if err := writeConfig(cfg, replicaConfigFor(path, env)); err != nil {
		return fmt.Errorf("inference box: write %s: %w", cfg, err)
	}
	defer os.Remove(cfg)

	var (
		lastErr error
		rMarker string
		rSeq    int64
	)
	for i := range max(d.Tries, 1) {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-d.Tick:
			}
			if ctx.Err() != nil {
				break
			}
		}
		m, s, ok, err := flushTry(ctx, d, cfg, path, marker, local)
		if err != nil {
			lastErr = err
			continue
		}
		lastErr, rMarker, rSeq = nil, m, s
		if ok {
			d.Logf(msgFlushShipped, local)
			return nil
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return refusef(nil, msgFlushBehind, local, markerShown(marker), rSeq, markerShown(rMarker))
}

// flushTry restores the replica once into a fresh temp name beside the
// database, reads the copy's marker and write_seq, and removes every name
// the restore made, whatever happened. ok is a copy of this database's
// history (marker) at or past local that passes the check; a copy that
// matches and fails the check is an error.
func flushTry(ctx context.Context, d FlushDeps, cfg, path, marker string, local int64) (m string, s int64, ok bool, err error) {
	tmp, err := tempDBName(filepath.Dir(path), ".flush")
	if err != nil {
		return "", 0, false, err
	}
	defer removeTempDB(tmp)
	out, err := d.Run(ctx, []string{LitestreamBin, "restore", "-config", cfg, "-o", tmp, path})
	if err != nil {
		return "", 0, false, fmt.Errorf("inference box: litestream restore: %s", runDetail(err, out))
	}
	if m, s, err = d.WriteSeq(ctx, tmp); err != nil {
		return "", 0, false, err
	}
	if m != marker || s < local {
		return m, s, false, nil
	}
	check := d.Check
	if check == nil {
		check = ops.CheckRestoredDB
	}
	if cerr := check(tmp); cerr != nil {
		return "", 0, false, refusef(cerr, msgFlushCheck, cerr)
	}
	return m, s, true, nil
}

// markerShown is a marker for flush.behind: "none" when there is none.
func markerShown(m string) string {
	if m == "" {
		return "none"
	}
	return shown(m)
}
