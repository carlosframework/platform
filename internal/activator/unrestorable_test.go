package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type recordedPage struct{ level, subject, body string }

// A wake whose replica holds files but no chain to start from fails: the
// instance is neither seeded nor started empty, the database path stays
// empty, and the operator is paged, once per host per hour however many
// wakes (a visitor's or a scheduled delivery's) keep finding it.
func TestUnrestorableReplicaFailsTheWakeAndPagesOnce(t *testing.T) {
	b := testExecBackend(t)
	clk := newPageClock()
	b.unrestorable = unrestorableState{now: clk.clock, after: clk.after}
	var mu sync.Mutex
	var pages []recordedPage
	b.Page = func(_ context.Context, level, subject, body string) error {
		mu.Lock()
		defer mu.Unlock()
		pages = append(pages, recordedPage{level, subject, body})
		return nil
	}
	swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
		return false, fmt.Errorf("restore: %w", lease.ErrNoRestorableBackup)
	})
	host := "shop.example.com"
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	for wake := range 3 {
		fresh, err := b.Restore(context.Background(), rt)
		if fresh || !errors.Is(err, lease.ErrNoRestorableBackup) {
			t.Fatalf("wake %d: fresh=%v err=%v, want the refusal and never a fresh boot", wake, fresh, err)
		}
		clk.advance(unrestorablePageWindow) // each wake in a page window of its own
	}
	if _, err := os.Stat(b.pathsFor(rt).dbPath); !os.IsNotExist(err) {
		t.Fatalf("the refused wake left a database at the path (stat: %v)", err)
	}
	if len(pages) != 1 {
		t.Fatalf("paged %d times over three refused wakes, want once: %+v", len(pages), pages)
	}
	if p := pages[0]; p.level != alerting.LevelIncident || !strings.Contains(p.subject, host) || !strings.Contains(p.body, host) {
		t.Fatalf("page = %+v, want an incident naming %s", p, host)
	}

	// Another host's refusal pages for itself.
	other := rt
	other.Host = "other.example.com"
	if _, err := b.Restore(context.Background(), other); !errors.Is(err, lease.ErrNoRestorableBackup) {
		t.Fatalf("other host: %v", err)
	}
	clk.advance(unrestorablePageWindow)
	if len(pages) != 2 {
		t.Fatalf("paged %d times after a second host's refusal, want 2", len(pages))
	}
}

// Any other restore failure is not this page's: a bucket outage is not an
// unusable backup.
func TestOtherRestoreFailuresDoNotPageAsUnrestorable(t *testing.T) {
	b := testExecBackend(t)
	paged := 0
	b.Page = func(context.Context, string, string, string) error { paged++; return nil }
	clk := newPageClock()
	b.unrestorable = unrestorableState{now: clk.clock, after: clk.after}
	swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
		return false, errors.New("bucket unreachable")
	})
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	if fresh, err := b.Restore(context.Background(), rt); fresh || err == nil {
		t.Fatalf("fresh=%v err=%v, want the error", fresh, err)
	}
	clk.advance(unrestorablePageWindow)
	if paged != 0 {
		t.Fatalf("a bucket error paged %d times as an unrestorable backup", paged)
	}
}

// unrestorableRig is a backend whose restores all find an unrestorable
// replica, on a clock the test moves, counting pages; fail makes the
// pager refuse, answer makes it answer that (alerting.PageDelivered's
// answers: nil, alerting.ErrNoSink, or a failure with or without
// alerting.ErrPartlyDelivered).
type unrestorableRig struct {
	b      *ExecBackend
	rt     registry.Route
	mu     sync.Mutex
	pages  int
	fail   bool
	answer error
	bodies []string
	clk    *pageClock
}

func newUnrestorableRig(t *testing.T) *unrestorableRig {
	r := &unrestorableRig{b: testExecBackend(t), clk: newPageClock()}
	r.b.Page = func(context.Context, string, string, string) error {
		t.Error("the unrestorable page went to Page, not PageDelivered")
		return nil
	}
	r.b.PageDelivered = func(_ context.Context, _, _, body string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.bodies = append(r.bodies, body)
		switch {
		case r.fail:
			return errors.New("sink down")
		case r.answer != nil:
			if errors.Is(r.answer, alerting.ErrPartlyDelivered) {
				r.pages++
			}
			return r.answer
		}
		r.pages++
		return nil
	}
	r.b.unrestorable = unrestorableState{now: r.clk.clock, after: r.clk.after}
	swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
		return false, fmt.Errorf("restore: %w", lease.ErrNoRestorableBackup)
	})
	r.rt = registry.Route{Host: "shop.example.com", Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	return r
}

// wake refuses the rig's wake and lets its page window close on the
// clock, so each wake pages as if alone (the grouping is
// unrestorable_group_test.go's).
func (r *unrestorableRig) wake(t *testing.T) {
	t.Helper()
	if _, err := r.b.Restore(context.Background(), r.rt); !errors.Is(err, lease.ErrNoRestorableBackup) {
		t.Fatalf("wake: %v, want the refusal", err)
	}
	r.clk.advance(unrestorablePageWindow)
}

// restart is the agent starting again on the same data directory: nothing
// in memory, the old timers dead, and the start's reload of what is owed.
func (r *unrestorableRig) restart() {
	at := r.clk.clock()
	r.clk = newPageClock()
	r.clk.now = at
	r.b.unrestorable = unrestorableState{now: r.clk.clock, after: r.clk.after}
	r.b.startUnrestorablePaging()
}

func (r *unrestorableRig) paged() int { r.mu.Lock(); defer r.mu.Unlock(); return r.pages }

func (r *unrestorableRig) advance(d time.Duration) { r.clk.advance(d) }

// The hour is kept on disk, in the agent's own directory, so an agent
// restart (the backend's memory gone) does not page again inside it
// (review round 1, P2-2), and the next page comes once the hour is over.
func TestUnrestorablePageSurvivesARestartAndExpires(t *testing.T) {
	r := newUnrestorableRig(t)
	r.wake(t)
	r.restart()
	r.advance(5 * time.Minute)
	r.wake(t)
	if got := r.paged(); got != 1 {
		t.Fatalf("paged %d times across a restart inside the hour, want 1", got)
	}
	r.advance(time.Hour)
	r.wake(t)
	if got := r.paged(); got != 2 {
		t.Fatalf("paged %d times once the hour was over, want 2", got)
	}
}

// A page the sink refused does not use up the hour: it is sent again (the
// retry's timer is unrestorable_group_test.go's).
func TestUnrestorableFailedPageDoesNotUseTheHour(t *testing.T) {
	r := newUnrestorableRig(t)
	r.fail = true
	r.wake(t)
	r.fail = false
	r.advance(unrestorableRetryEvery) // no wake: the retry's own timer
	if got := r.paged(); got != 1 {
		t.Fatalf("paged %d times after a refused page, want it sent again", got)
	}
	r.wake(t)
	if got := r.paged(); got != 1 {
		t.Fatalf("paged %d times, want once after the delivered page", got)
	}
}

// Wakes side by side page once.
func TestUnrestorableConcurrentWakesPageOnce(t *testing.T) {
	r := newUnrestorableRig(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		goTracked(func() { defer wg.Done(); _, _ = r.b.Restore(context.Background(), r.rt) })
	}
	wg.Wait()
	r.advance(unrestorablePageWindow)
	if got := r.paged(); got != 1 {
		t.Fatalf("paged %d times over eight concurrent wakes, want 1", got)
	}
}

// The page never says nothing was deleted: a path before the restore may
// have (review round 1, P1-2).
func TestUnrestorablePageClaimsNoDeletion(t *testing.T) {
	for _, s := range []string{unrestorablePageSubject, unrestorablePageBody, unrestorableGroupSubject, unrestorableGroupBody, unrestorableGroupLine} {
		if strings.Contains(strings.ToLower(s), "delete") {
			t.Fatalf("page text %q speaks of deletion", s)
		}
	}
}

// A page one sink accepted uses the hour, though another refused it: it
// reached someone, and paging again each wake floods that sink (review
// round 2, P2-1).
func TestUnrestorablePartlyDeliveredPageUsesTheHour(t *testing.T) {
	r := newUnrestorableRig(t)
	r.answer = errors.Join(errors.New("sns: AccessDenied"), alerting.ErrPartlyDelivered)
	r.wake(t)
	r.restart() // and across a restart
	r.wake(t)
	if got := r.paged(); got != 1 {
		t.Fatalf("paged %d times after a partly delivered page, want 1", got)
	}
}

// With no sink configured nothing was delivered, so no stamp is written:
// the hour is not on disk to suppress the first real page (review round
// 2, P2-1), and the host stays owed (round 8, P1-3).
func TestUnrestorableNoSinkWritesNoStamp(t *testing.T) {
	r := newUnrestorableRig(t)
	r.answer = alerting.ErrNoSink
	r.wake(t)
	if _, err := os.Lstat(unrestorableStampPath(r.b.DataDir, r.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("a page with no sink left a stamp (lstat: %v)", err)
	}
	if _, err := os.Lstat(unrestorableOwedPath(r.b.DataDir, r.rt.Host)); err != nil {
		t.Fatalf("a page with no sink dropped the host's debt: %v", err)
	}
}

// The stamp is the agent's own state: never beside the database, where
// an offline move would read it as the app's file and refuse to seal, and
// gone once a restore succeeds. Both layouts (review round 2, P1-3).
func TestUnrestorableStampStaysOutOfTheInstance(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "nested"}[nested], func(t *testing.T) {
			r := newUnrestorableRig(t)
			host := r.rt.Host
			if r.b.RunDirOverride == "" {
				r.b.RunDirOverride = t.TempDir()
			}
			flatSock, nestedSock := r.b.layoutInputs().sockets(host)
			r.rt.DBPath, r.rt.Socket = provision.DefaultDBPath(r.b.DataDir, host), flatSock
			if nested {
				r.rt.DBPath, r.rt.Socket = provision.NestedDBPath(r.b.DataDir, host), nestedSock
			}
			p := r.b.pathsFor(r.rt)
			if want := map[bool]Layout{false: LayoutFlat, true: LayoutNested}[nested]; p.layout != want {
				t.Fatalf("the rig chose layout %v, want %v", p.layout, want)
			}
			dbPath := p.dbPath
			if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
				t.Fatal(err)
			}
			r.wake(t)
			stamp := unrestorableStampPath(r.b.DataDir, host)
			if _, err := os.Lstat(stamp); err != nil {
				t.Fatalf("no stamp after a delivered page: %v", err)
			}
			if strings.HasPrefix(stamp, filepath.Dir(dbPath)+string(filepath.Separator)) && filepath.Dir(stamp) == filepath.Dir(dbPath) {
				t.Fatalf("the stamp %s is beside the database %s", stamp, dbPath)
			}
			if strings.Contains(filepath.Base(stamp), host) {
				t.Fatalf("the stamp %s carries the host's name, which layout reads as the host's file", stamp)
			}

			// The replica is repaired: the next wake restores.
			swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
				return true, writeMinimalSQLite(out)
			})
			if _, err := r.b.Restore(context.Background(), r.rt); err != nil {
				t.Fatalf("restore after the repair: %v", err)
			}
			if _, err := os.Lstat(stamp); !os.IsNotExist(err) {
				t.Fatalf("the stamp outlived a successful restore (lstat: %v)", err)
			}

			// Nothing of the page's is among the instance's own files: the
			// database's directory (nested) or the host's names in the data
			// directory (flat) hold the database and nothing else, so an
			// offline move has nothing to refuse. Layout's own reading of the
			// stamp directory is fenced in internal/layout
			// (TestUnrestorablePageStampsAreThePlatforms).
			dir := filepath.Dir(dbPath)
			ents, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range ents {
				name := e.Name()
				if nested || strings.HasPrefix(name, host) {
					if name != filepath.Base(dbPath) && name != filepath.Base(dbPath)+"-wal" && name != filepath.Base(dbPath)+"-shm" {
						t.Fatalf("%s holds %s beside the database", dir, name)
					}
				}
			}
		})
	}
}

// A restore that succeeds ends the hour: a fault found again inside it is
// a new fault, and pages (review round 3, P2-2).
func TestUnrestorableRepairEndsTheHour(t *testing.T) {
	r := newUnrestorableRig(t)
	r.wake(t)
	swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return false, err
		}
		return true, writeMinimalSQLite(out)
	})
	if _, err := r.b.Restore(context.Background(), r.rt); err != nil {
		t.Fatalf("restore after the repair: %v", err)
	}
	if err := os.Remove(r.b.pathsFor(r.rt).dbPath); err != nil {
		t.Fatal(err)
	}
	swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
		return false, fmt.Errorf("restore: %w", lease.ErrNoChainStart)
	})
	r.advance(10 * time.Minute)
	r.wake(t)
	if got := r.paged(); got != 2 {
		t.Fatalf("paged %d times, want the fault after the repair to page again", got)
	}
}

// A restore that succeeds while the page about the fault is still being
// sent leaves no hour behind when that page settles: no stamp, no claim.
func TestUnrestorableRepairDuringThePageEndsTheHour(t *testing.T) {
	r := newUnrestorableRig(t)
	send := r.b.PageDelivered
	r.b.PageDelivered = func(ctx context.Context, level, subject, body string) error {
		err := send(ctx, level, subject, body)
		r.b.clearUnrestorable(r.rt.Host) // the repaired copy's restore
		return err
	}
	r.wake(t)
	if _, err := os.Lstat(unrestorableStampPath(r.b.DataDir, r.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("a page settled after the repair left a stamp (lstat: %v)", err)
	}
	r.b.PageDelivered = send
	r.advance(10 * time.Minute)
	r.wake(t)
	if got := r.paged(); got != 2 {
		t.Fatalf("paged %d times, want the fault after the repair to page again", got)
	}
}
