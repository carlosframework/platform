package rollout

// Rootfs apps Plan 3, Group R (controller ruling, R2 fix round 2): an agent
// that dies while a rootfs build's release runs recovers exactly as a binary
// attempt does. The adoption's write-ahead intent becomes B's failure when
// the next agent opens the book; B stays off the host until it is retried
// explicitly; and the retry runs B's release again before B's web, because
// the row's committed good build is still A (the activator's releaseDue,
// read through committedGood: TestRestartAfterAnOverlapRunsNoRelease and
// TestRetryAfterACrashRunsTheReleaseAgain pin that half).

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

func TestACrashedReleaseRecoversAsABinaryAttemptDoes(t *testing.T) {
	for _, rootfs := range []bool{true, false} {
		t.Run(map[bool]string{true: "rootfs", false: "binary (unchanged)"}[rootfs], func(t *testing.T) {
			h := newHarness(t, "a")
			if rootfs {
				r := h.rows.get("a")
				r.Runtime = registry.RuntimeRootfsV1
				h.rows.put(r)
			}
			dir := h.onDisk()
			h.stage("v2")
			// The fake activator's Swap, modelled on the real one's order:
			// for a rootfs row, B's release runs first when B is not the
			// row's committed good build (releaseDue on committedGood),
			// then B's web. The first agent's attempt dies in the release.
			var (
				mu     sync.Mutex
				order  []string
				causes []activator.Cause
				runs   atomic.Int32
			)
			note := func(s string) {
				mu.Lock()
				order = append(order, s)
				mu.Unlock()
			}
			reached, park := make(chan struct{}), make(chan struct{})
			h.act.outcome = func(a activator.Attempt) activator.SwapOutcome {
				if a.Build != "v2" {
					return activator.SwapDone
				}
				mu.Lock()
				causes = append(causes, a.Cause)
				mu.Unlock()
				if row := h.rows.get(a.Host); row.Rootfs() && row.GoodVersion != a.Build {
					note("release:" + a.Build)
				}
				if runs.Add(1) == 1 {
					close(reached)
					<-park // the agent dies here
					return activator.SwapAbandoned
				}
				note("web:" + a.Build)
				return activator.SwapDone
			}
			first := h.m
			t.Cleanup(func() {
				close(park)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				first.Close(ctx)
				h.m.Close(ctx)
			})
			h.install("v2", "a")
			h.pass()
			select {
			case <-reached:
			case <-time.After(10 * time.Second):
				t.Fatal("the adoption never reached the activator")
			}
			if in, ok := fileOf(t, dir).Intents["a"]; !ok || in.Build != "v2" || in.Mode != "overlap" {
				t.Fatalf("the intent on disk at the crash: %+v, %v", in, ok)
			}

			// The next agent opens the book: the intent is B's failure, as
			// for any execution that did not record its outcome.
			b, err := OpenFailureBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			if b.Reconciled() != 1 || !b.Blocks("bab", "blog", "v2", "a", false) {
				t.Fatalf("reopened: reconciled %d, v2 blocked %v; want B's failure", b.Reconciled(), b.Blocks("bab", "blog", "v2", "a", false))
			}
			if err := b.Flush(); err != nil {
				t.Fatal(err)
			}
			h.restartOn(b)
			h.pass()
			time.Sleep(200 * time.Millisecond)
			if n := runs.Load(); n != 1 {
				t.Fatalf("v2 ran %d times before a retry: its failure must keep it off the host", n)
			}

			// The explicit retry: B runs again, its release first (the row's
			// good build is still v1), then its web.
			if got := h.rows.get("a").GoodVersion; got != "v1" {
				t.Fatalf("the row's good build is %q before the retry; want v1", got)
			}
			if !h.retry("a", "v2") {
				t.Fatal("the retry of v2 cleared nothing")
			}
			h.pass()
			waitFor(t, "a on v2 after the retry", func() bool { return h.servingAll("v2", "a") })
			mu.Lock()
			gotOrder, gotCauses := slices.Clone(order), slices.Clone(causes)
			mu.Unlock()
			want := []string{"web:v2"}
			if rootfs {
				want = []string{"release:v2", "release:v2", "web:v2"}
			}
			if !slices.Equal(gotOrder, want) {
				t.Fatalf("the activator saw %v; want %v (one release before the crash, one for the retry, then web)", gotOrder, want)
			}
			if len(gotCauses) != 2 || gotCauses[1] != activator.CauseRetry {
				t.Fatalf("attempt causes %v; want the retry second", gotCauses)
			}
			waitFor(t, "v2 recorded good", func() bool { return h.rows.get("a").GoodVersion == "v2" })
		})
	}
}
