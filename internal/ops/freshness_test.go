package ops

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// writeWALCounterDB is writeCounterDB's source in WAL mode: the writes are
// made with a rollback journal, so the counter is high, and then the file
// is switched to WAL, which marks header bytes 18 and 19.
func writeWALCounterDB(t *testing.T, path string, writes int) {
	t.Helper()
	writeCounterDB(t, path, writes)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 20 || b[18] != 2 || b[19] != 2 {
		t.Fatalf("fixture: %s is not marked WAL in its header", path)
	}
}

// writeMixedCounterDB is writeCounterDB's source with header bytes 18 and 19
// (the file format write and read versions) set to 1 and 2: neither the
// rollback-journal pair (1,1) nor the WAL pair (2,2). SQLite reads byte 19
// to decide whether to open a WAL, so such a file is no evidence of
// rollback-journal mode.
func writeMixedCounterDB(t *testing.T, path string, writes int) {
	t.Helper()
	writeCounterDB(t, path, writes)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{1, 2}, 18); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// damageSignatureNUL sets byte 15 of a SQLite file, the NUL that ends the
// 16-byte signature "SQLite format 3\x00", to 1. SQLite refuses such a file
// as not a database; its counter and mode bytes are untouched.
func damageSignatureNUL(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{1}, 15); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// Every row of the freshness table (spec §5.3): only affirmative evidence
// is current. A copy behind a recently written source, and any copy of a
// WAL-mode source that is not behind, could not be judged.
func TestFreshnessOutcomes(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal.db")
	writeCounterDB(t, journal, 9)
	wal := filepath.Join(dir, "wal.db")
	writeWALCounterDB(t, wal, 9)
	mixed := filepath.Join(dir, "mixed.db")
	writeMixedCounterDB(t, mixed, 9)
	behind := filepath.Join(dir, "behind.db")
	writeCounterDB(t, behind, 1)
	ahead := filepath.Join(dir, "ahead.db")
	writeCounterDB(t, ahead, 40)
	junk := filepath.Join(dir, "junk.db")
	if err := os.WriteFile(junk, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}

	long := time.Now().Add(-2 * time.Hour)
	recent := time.Now()
	const lag = "behind a write made in the last 15 minutes"
	const walWhy = "WAL mode, where the change counter does not track writes"
	const mixedWhy = "journal mode not recognised: header bytes 18 and 19 are 1 and 2"
	for _, c := range []struct {
		name, src, restored string
		modTime             time.Time
		want                freshness
		detail              string // "" for any
	}{
		{"journal, behind, quiet", journal, behind, long, freshnessStale, ""},
		{"WAL, behind, quiet", wal, behind, long, freshnessStale, ""},
		{"journal, behind, written recently", journal, behind, recent, freshnessUnknown, lag},
		{"WAL, behind, written recently", wal, behind, recent, freshnessUnknown, lag},
		{"WAL, level", wal, wal, long, freshnessUnknown, walWhy},
		{"WAL, ahead", wal, ahead, long, freshnessUnknown, walWhy},
		{"WAL, level, written recently", wal, wal, recent, freshnessUnknown, walWhy},
		{"mixed versions, behind, quiet", mixed, behind, long, freshnessUnknown, mixedWhy},
		{"mixed versions, behind, written recently", mixed, behind, recent, freshnessUnknown, mixedWhy},
		{"mixed versions, level", mixed, mixed, long, freshnessUnknown, mixedWhy},
		{"mixed versions, ahead", mixed, ahead, long, freshnessUnknown, mixedWhy},
		{"journal, level", journal, journal, long, freshnessNotBehind, ""},
		{"journal, ahead", journal, ahead, long, freshnessNotBehind, ""},
		{"journal, level, written recently", journal, journal, recent, freshnessNotBehind, ""},
		{"source missing", filepath.Join(dir, "absent.db"), behind, long, freshnessNoSource, ""},
		{"source unreadable", junk, behind, long, freshnessUnknown, ""},
		{"copy unreadable", journal, junk, long, freshnessUnknown, ""},
	} {
		if err := os.Chtimes(c.src, c.modTime, c.modTime); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		got, detail := replicaFreshness(c.src, c.restored)
		if got != c.want || (c.detail != "" && detail != c.detail) {
			t.Errorf("%s: %v (%q), want %v (%q)", c.name, got, detail, c.want, c.detail)
		}
	}
}

// The box drill says, for each copy, that it restored and what its
// freshness is, and never counts an unknown freshness as current: the
// summary says how many are current and how many could not be judged. An
// unknown is no failure, so the run still exits clean, and each database is
// restored once, as before.
func TestRestoreVerifyUnknownIsNotBehindEvidence(t *testing.T) {
	srcDir := t.TempDir()
	journal := filepath.Join(srcDir, "journal.db")
	writeCounterDB(t, journal, 3)
	wal := filepath.Join(srcDir, "wal.db")
	writeWALCounterDB(t, wal, 3)
	busy := filepath.Join(srcDir, "busy.db")
	writeCounterDB(t, busy, 1)
	busyCopy, err := os.ReadFile(busy) // replicated, then written again just now
	if err != nil {
		t.Fatal(err)
	}
	writeCounterDB(t, busy, 5)
	mixed := filepath.Join(srcDir, "mixed.db")
	writeMixedCounterDB(t, mixed, 3)
	damaged := filepath.Join(srcDir, "damaged.db")
	writeCounterDB(t, damaged, 3)

	copies := map[string][]byte{busy: busyCopy}
	for _, p := range []string{journal, wal, mixed, damaged} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		copies[p] = b
	}
	// The copy is the clean file; only the source's signature is damaged,
	// so its (1,1) mode and level counter are no evidence.
	damageSignatureNUL(t, damaged)
	var mu sync.Mutex
	restores := map[string]int{}
	prev := restoreAndCheckFn
	restoreAndCheckFn = func(_, _, dbPath, tmpDir string) error {
		mu.Lock()
		restores[dbPath]++
		mu.Unlock()
		return os.WriteFile(filepath.Join(tmpDir, filepath.Base(dbPath)), copies[dbPath], 0o600)
	}
	t.Cleanup(func() { restoreAndCheckFn = prev })

	run := func(dbs ...string) (string, error) {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "litestream.yml")
		if err := os.WriteFile(cfgPath, []byte(LitestreamConfig(dbs, "b", "p", "eu-west-1")), 0o644); err != nil {
			t.Fatal(err)
		}
		var err error
		out := captureStdout(t, func() { err = RestoreVerify("litestream", cfgPath, t.TempDir()) })
		return out, err
	}

	out, err := run(journal, wal, busy)
	if err != nil {
		t.Fatalf("RestoreVerify = %v, want nil: an unknown freshness is not a failure", err)
	}
	for _, line := range []string{
		"NOT BEHIND " + journal + " (restored clean, change counter not behind the live file)",
		"UNKNOWN " + wal + " (restored clean, freshness unknown: WAL mode, where the change counter does not track writes)",
		"UNKNOWN " + busy + " (restored clean, freshness unknown: behind a write made in the last 15 minutes)",
		"restore-verify: 1 not behind, 2 restored with unknown freshness, 0 behind or missing sources, 0 failed restores",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "and are current") {
		t.Errorf("a run with unknown freshness claimed every replica current:\n%s", out)
	}
	for _, p := range []string{journal, wal, busy} {
		if restores[p] != 1 {
			t.Errorf("%s restored %d times, want once", p, restores[p])
		}
	}

	// A source whose header names neither journal mode is not current,
	// level or not.
	out, err = run(journal, mixed)
	if err != nil {
		t.Fatalf("RestoreVerify with a mixed-version source = %v, want nil", err)
	}
	for _, line := range []string{
		"UNKNOWN " + mixed + " (restored clean, freshness unknown: journal mode not recognised: header bytes 18 and 19 are 1 and 2)",
		"restore-verify: 1 not behind, 1 restored with unknown freshness, 0 behind or missing sources, 0 failed restores",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}

	out, err = run(journal, damaged)
	if err != nil {
		t.Fatalf("RestoreVerify with a damaged source signature = %v, want nil", err)
	}
	for _, line := range []string{
		"UNKNOWN " + damaged + " (restored clean, freshness unknown: source header unreadable: not a SQLite database)",
		"restore-verify: 1 not behind, 1 restored with unknown freshness, 0 behind or missing sources, 0 failed restores",
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}

	out, err = run(journal)
	if err != nil {
		t.Fatalf("RestoreVerify of a current replica = %v", err)
	}
	if want := "restore-verify: 1 not behind, 0 restored with unknown freshness, 0 behind or missing sources, 0 failed restores\n"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

// A frozen copy and a source that advanced after replication stopped.
// Without access to the source we cannot prove staleness, even after the
// grace period. A clean restore must not be reported as current.
func TestRestoreVerifyFrozenUnreadable(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "live.db")
	writeCounterDB(t, live, 2)
	frozen, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	writeCounterDB(t, live, 20)
	old := time.Now().Add(-2 * staleGrace)
	if err := os.Chtimes(live, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(live, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ChangeCounter(live); err == nil {
		t.Skip("test process can read mode 000 files")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken.db")
	stale := filepath.Join(dir, "stale.db")
	writeCounterDB(t, stale, 20)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	swap(t, &retryDelay, 0)
	swap(t, &restoreAndCheckFn, func(_, _, path, tmp string) error {
		if path == broken {
			return os.ErrInvalid
		}
		dst := filepath.Join(tmp, filepath.Base(path))
		if err := os.WriteFile(dst, frozen, 0o600); err != nil {
			return err
		}
		return CheckRestoredDB(dst)
	})
	for _, paths := range [][]string{{live}, {live, broken, stale}} {
		cfg := filepath.Join(dir, "litestream.yml")
		if err := os.WriteFile(cfg, []byte(LitestreamConfig(paths, "b", "p", "eu-west-1")), 0o600); err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		out := captureStdout(t, func() { err = RestoreVerify("litestream", cfg, tmp) })
		if (err != nil) != (len(paths) > 1) || strings.Contains(out, "ok    "+live) || !strings.Contains(out, "source header unreadable") {
			t.Errorf("unexpected verdict: %v\n%s", err, out)
		}
		summary := "restore-verify: 0 not behind, 1 restored with unknown freshness, 0 behind or missing sources, 0 failed restores"
		if len(paths) > 1 {
			summary = "restore-verify: 0 not behind, 1 restored with unknown freshness, 1 behind or missing sources, 1 failed restores"
		}
		if !strings.Contains(out, "UNKNOWN "+live) || !strings.Contains(out, summary+"\n") {
			t.Errorf("missing unknown row or count: %s", out)
		}
		if len(paths) > 1 && (!strings.Contains(out, "BEHIND "+stale) || !strings.Contains(out, "FAIL  "+broken)) {
			t.Errorf("missing failure: %s", out)
		}
	}
}

// Both journals must limit their claim to the evidence available. Use a
// different, structurally valid DB with the same counter, then the same
// header prefix that used to pass for a complete live database.
func TestDrillsReplacedAndTruncatedSource(t *testing.T) {
	const host = "held.example.com"
	fx := newRunFx(t, host)
	fx.writeSelf(fxSelf, false)
	fx.holdLease(host)
	path := filepath.Join(fx.dataDir, host+".db")
	writeCounterDB(t, path, 1)
	frozen, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	counter, err := ChangeCounter(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(fx.dataDir, "other.db")
	db, err := sql.Open("sqlite", replacement)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("CREATE TABLE unrelated(n); INSERT INTO unrelated VALUES (42)")
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatalf("seed: %v, close: %v", err, closeErr)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if n, err := ChangeCounter(path); err != nil || n != counter {
		t.Fatalf("replacement counter %d, %v, want %d", n, err, counter)
	}
	cfg := filepath.Join(fx.dataDir, "litestream.yml")
	if err := os.WriteFile(cfg, []byte(LitestreamConfig([]string{path}, "b", "p", "eu-west-1")), 0o600); err != nil {
		t.Fatal(err)
	}
	swap(t, &restoreAndCheckFn, func(_, _, src, tmp string) error {
		out := filepath.Join(tmp, filepath.Base(src))
		if err := os.WriteFile(out, frozen, 0o600); err != nil {
			return err
		}
		return CheckRestoredDB(out)
	})
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return counter, nil })
	for _, size := range []int64{-1, 100, 28} {
		if size >= 0 {
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
		}
		tmp := t.TempDir()
		var code int
		box := captureStdout(t, func() { err = RestoreVerify("litestream", cfg, tmp) })
		agent := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
		if err != nil || code != 0 {
			t.Fatalf("size %d: box %v, agent %d", size, err, code)
		}
		for _, out := range []string{box, agent} {
			for _, claim := range []string{"ok ", "current", "up to date", "confirmed"} {
				if strings.Contains(out, claim) {
					t.Errorf("size %d, unsupported claim %q: %s", size, claim, out)
				}
			}
			if strings.Contains(out, "UNKNOWN ") != (size >= 0) || strings.Contains(out, "NOT BEHIND ") != (size < 0) {
				t.Errorf("size %d: %s", size, out)
			}
		}
	}
}

func TestBusyWALMainFileCannotEstablishFreshness(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "writer.db")
	writeWALCounterDB(t, path, 1)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "restored.db")
	if err := os.WriteFile(copyPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0; INSERT INTO t DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO t DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() <= 32 {
		t.Fatalf("missing committed WAL frames: %v", err)
	}
	if f, why := replicaFreshness(path, copyPath); f != freshnessUnknown {
		t.Fatalf("busy WAL: %v (%s)", f, why)
	}
}

func TestDrillHeaderRequiresCompleteSQLitePages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "header.db")
	writeCounterDB(t, path, 1)
	clean, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func([]byte) []byte{
		"only counter":          func(b []byte) []byte { return b[:28] },
		"only header":           func(b []byte) []byte { return b[:100] },
		"partial last page":     func(b []byte) []byte { return b[:len(b)-1] },
		"page size":             func(b []byte) []byte { b[16], b[17] = 3, 0; return b },
		"payload fractions":     func(b []byte) []byte { b[21] = 0; return b },
		"invalid schema format": func(b []byte) []byte { b[47] = 5; return b },
		"invalid encoding":      func(b []byte) []byte { b[59] = 4; return b },
		"reserved bytes":        func(b []byte) []byte { b[72] = 1; return b },
		"declared pages missing": func(b []byte) []byte {
			copy(b[92:96], b[24:28])
			b[28] = 0x7f
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, damage(append([]byte(nil), clean...)), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := drillHeader(path); err == nil {
				t.Fatal("malformed file accepted as counter evidence")
			}
		})
	}
}
