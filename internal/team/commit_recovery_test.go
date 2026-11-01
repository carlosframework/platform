package team

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The helper exits without Close, defers, or test cleanup: SQLite and the
// kernel must recover the abandoned transaction and lock themselves.
func TestCommitCrashHelper(t *testing.T) {
	path := os.Getenv("TEAM_COMMIT_CRASH_PATH")
	if path == "" {
		return
	}
	clock := NewFakeClock(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	opts := Options{Clock: clock, Authority: NewFakeAuthority(clock, 5*time.Second)}
	stage := os.Getenv("TEAM_COMMIT_CRASH_STAGE")
	hook := func(at string) error {
		if at == stage {
			os.Exit(73)
		}
		return nil
	}
	if os.Getenv("TEAM_COMMIT_CRASH_OPEN") == "1" {
		opts.commitHook = hook
	}
	s, err := Open(context.Background(), path, opts)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TEAM_COMMIT_CRASH_OPEN") != "1" {
		_, err = s.Resume(context.Background())
		if err == nil {
			s.commitHook = hook
			err = s.tx(context.Background(), func(tx *sql.Tx) error { return nil })
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(74)
}

func TestProcessCrashAtCommitBoundary(t *testing.T) {
	for _, mode := range []string{"transaction", "reopen", "first_open"} {
		opening := mode != "transaction"
		for _, stage := range []string{"before_commit", "after_commit"} {
			name := mode + "/" + stage
			t.Run(name, func(t *testing.T) {
				e := newEnv(t)
				e.crash()
				if mode == "first_open" {
					e.path = filepath.Join(e.dir, "fresh.db")
				}
				for round := 0; round < 2; round++ {
					exe, err := os.Executable()
					must(t, err)
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCommitCrashHelper$")
					cmd.Dir = e.dir
					cmd.Env = append(os.Environ(), "TEAM_COMMIT_CRASH_PATH="+e.path, "TEAM_COMMIT_CRASH_STAGE="+stage)
					if opening {
						cmd.Env = append(cmd.Env, "TEAM_COMMIT_CRASH_OPEN=1")
					}
					out, err := cmd.CombinedOutput()
					cancel()
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 73 {
						t.Fatalf("helper did not reach crash boundary: %v\n%s", err, out)
					}
				}
				e.openNoResume()
				rr, err := e.store.Resume(e.ctx)
				must(t, err)
				if !rr.Resumed || rr.Quarantine {
					t.Fatalf("ordinary process crash treated as restore: %+v", rr)
				}
			})
		}
	}
}

func TestWitnessFailureStopsHandleUntilReopen(t *testing.T) {
	e := newEnv(t)
	inc, revision, _, err := readMarker(e.store.marker)
	must(t, err)
	// A directory at the temporary-file path forces a real write failure.
	must(t, os.Mkdir(e.store.marker+".tmp", 0o700))
	_, err = e.store.Status(e.ctx)
	wantCode(t, err, CodeInvalid)
	var dbRevision int64
	must(t, e.store.db.QueryRow(`SELECT revision FROM service WHERE id=1`).Scan(&dbRevision))
	if dbRevision != revision+1 {
		t.Fatalf("database advanced from %d to %d", revision, dbRevision)
	}
	mInc, mRevision, _, err := readMarker(e.store.marker)
	must(t, err)
	if mInc != inc || mRevision != revision {
		t.Fatal("failed witness changed the published position")
	}
	_, err = e.store.CreateJob(e.ctx, softwareSpec(SoftwareSteps(false)))
	wantCode(t, err, CodeStaleStore)
	_, err = e.store.Status(e.ctx)
	wantCode(t, err, CodeStaleStore)
	must(t, e.store.db.QueryRow(`SELECT revision FROM service WHERE id=1`).Scan(&dbRevision))
	if dbRevision != revision+1 {
		t.Fatal("poisoned handle widened the unpublished gap")
	}
	must(t, os.Remove(e.store.marker+".tmp"))
	// Even once storage is writable again, this handle cannot continue.
	wantCode(t, e.store.Close(), CodeStaleStore)
	e.store = nil
	e.openNoResume()
	rr, err := e.store.Resume(e.ctx)
	must(t, err)
	if !rr.Resumed || rr.Quarantine {
		t.Fatalf("single unpublished commit did not recover: %+v", rr)
	}
	e.createJob(softwareSpec(SoftwareSteps(false)))
}

func TestCommitGuardExcludesReplacementOpen(t *testing.T) {
	e := newEnv(t)
	committed, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	e.store.commitHook = func(stage string) error {
		if stage == "after_commit" {
			close(committed)
			<-release
		}
		return nil
	}
	go func() {
		done <- e.store.tx(e.ctx, func(*sql.Tx) error { return nil })
	}()
	t.Cleanup(finish)
	<-committed
	ctx, cancel := context.WithTimeout(e.ctx, 50*time.Millisecond)
	replacement, err := Open(ctx, e.path, e.options())
	cancel()
	if replacement != nil {
		_ = replacement.Close()
		t.Fatal("replacement opened during an unpublished commit")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("replacement did not wait on the shared guard: %v", err)
	}
	finish()
	must(t, <-done)
	e.store.commitHook = nil
	old := e.store
	e.openNoResume()
	_, err = old.Status(e.ctx)
	wantCode(t, err, CodeStaleStore)
	_ = old.Close()
	rr, err := e.store.Resume(e.ctx)
	must(t, err)
	if !rr.Resumed {
		t.Fatalf("replacement failed recovery: %+v", rr)
	}
}

func TestRestoreDoesNotReuseWitnessIncarnation(t *testing.T) {
	e := newEnv(t)
	backup := e.snapshot()
	e.crash()
	e.open()
	st, err := e.store.Status(e.ctx)
	must(t, err)
	must(t, e.store.Close())
	e.store = nil
	raw, err := os.ReadFile(backup)
	must(t, err)
	must(t, os.WriteFile(e.path, raw, 0o600))
	e.openNoResume()
	restored, err := e.store.Status(e.ctx)
	must(t, err)
	if restored.Incarnation <= st.Incarnation || !restored.Quarantine {
		t.Fatalf("restored store reused an owner: old %+v, restored %+v", st, restored)
	}
}
