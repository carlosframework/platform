package host

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

const replicaPlacementLogPrefix = "agent: replica placement "

// replicaRetiringWorker is a worker whose only work is to report rec's host
// retired from box a, through retired.
func replicaRetiringWorker(t *testing.T, retired func(context.Context, replicas.Identity, uint64) error) (*replicaPlacementWorker, provision.Record) {
	t.Helper()
	rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), RecordSeq: 1, ReplicaAssignment: &replicas.Assignment{Revision: 3, Desired: 1, Boxes: []string{"b"}, Retiring: []string{"a"}}}
	w := &replicaPlacementWorker{reg: testRegistry(t), box: "a", quiet: func(string) bool { return true }, empty: func(registry.Route) error { return nil }, retired: retired}
	w.observe(rec)
	return w, rec
}

// A placement that keeps failing says so once for each wait of its backoff,
// with the host, the step and the error.
func TestReplicaPlacementLogsOncePerBackoffStep(t *testing.T) {
	logs := captureLogBuffer(t)
	ctx := context.Background()
	attempts := 0
	w, rec := replicaRetiringWorker(t, func(context.Context, replicas.Identity, uint64) error {
		attempts++
		return errors.New("console said no")
	})
	now := time.Now()
	for _, c := range []struct {
		at       time.Duration
		attempts int
	}{
		{0, 1},
		{0, 1}, // inside the first second's wait
		{time.Second, 2},
		{2 * time.Second, 2}, // the wait is two seconds now
		{3 * time.Second, 3},
		{6 * time.Second, 3},
		{7 * time.Second, 4},
	} {
		w.run(ctx, now.Add(c.at))
		if attempts != c.attempts {
			t.Fatalf("at +%s: %d attempts, want %d: the backoff changed", c.at, attempts, c.attempts)
		}
		if got := logs.count(replicaPlacementLogPrefix); got != c.attempts {
			t.Fatalf("at +%s: %d lines for %d backoff steps:\n%s", c.at, got, c.attempts, logs.String())
		}
	}
	line, _, _ := strings.Cut(logs.String(), "\n")
	for _, want := range []string{rec.Host, "retire", "console said no"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q does not name %q", line, want)
		}
	}
}

// A record that moves while an attempt is out leaves the backoff where it
// was, so the next tick tries again at once. Those attempts share one step
// and one line, however many there are.
func TestReplicaPlacementTightRetryLoopLogsOnce(t *testing.T) {
	logs := captureLogBuffer(t)
	ctx := context.Background()
	attempts := 0
	var moved func()
	w, rec := replicaRetiringWorker(t, func(context.Context, replicas.Identity, uint64) error {
		attempts++
		if moved != nil {
			moved()
		}
		return errors.New("console said no")
	})
	moved = func() {
		rec.RecordSeq++
		w.observe(rec)
	}
	now := time.Now()
	for i := 1; i <= 20; i++ {
		w.run(ctx, now)
		if attempts != i {
			t.Fatalf("pass %d: %d attempts: a moved record must still retry at once", i, attempts)
		}
	}
	if got := logs.count(replicaPlacementLogPrefix); got != 1 {
		t.Fatalf("%d lines for 20 attempts in one backoff step, want 1:\n%s", got, logs.String())
	}

	// With the record still, this attempt ends the step: it has been logged
	// already, and the next step gets its own line.
	moved = nil
	w.run(ctx, now)
	if p := w.pending[rec.Host]; p.delay != time.Second || !p.retry.Equal(now.Add(time.Second)) {
		t.Fatalf("backoff after the step: delay %s, retry %s", p.delay, p.retry.Sub(now))
	}
	if got := logs.count(replicaPlacementLogPrefix); got != 1 {
		t.Fatalf("%d lines after the step ended, want 1:\n%s", got, logs.String())
	}
	w.run(ctx, now.Add(time.Second))
	if got := logs.count(replicaPlacementLogPrefix); got != 2 {
		t.Fatalf("%d lines in the second step, want 2:\n%s", got, logs.String())
	}

	// A new revision starts its backoff again, and its first failure is news.
	next := *rec.ReplicaAssignment
	next.Revision++
	rec.ReplicaAssignment = &next
	rec.RecordSeq++
	w.observe(rec)
	w.run(ctx, now.Add(time.Second))
	if got := logs.count(replicaPlacementLogPrefix); got != 3 {
		t.Fatalf("%d lines after a new revision, want 3:\n%s", got, logs.String())
	}
}

// A registry that cannot answer is a failure of its own, not an absent route:
// it is named once per backoff step, and the backoff runs as it always did.
func TestReplicaPlacementLogsRegistryFailure(t *testing.T) {
	logs := captureLogBuffer(t)
	ctx := context.Background()
	w, rec := replicaRetiringWorker(t, func(context.Context, replicas.Identity, uint64) error {
		t.Error("retired with no route read")
		return nil
	})
	if err := w.reg.Close(); err != nil {
		t.Fatal(err)
	}
	_, cause := w.reg.Get(rec.Host)
	if cause == nil {
		t.Fatal("a closed registry answered")
	}
	now := time.Now()
	for _, c := range []struct {
		at, delay, retry time.Duration
		lines            int
	}{
		{0, time.Second, time.Second, 1},
		{0, time.Second, time.Second, 1}, // inside the first wait
		{time.Second, 2 * time.Second, 3 * time.Second, 2},
		{2 * time.Second, 2 * time.Second, 3 * time.Second, 2}, // inside the second
		{3 * time.Second, 4 * time.Second, 7 * time.Second, 3},
	} {
		w.run(ctx, now.Add(c.at))
		if p := w.pending[rec.Host]; p.delay != c.delay || !p.retry.Equal(now.Add(c.retry)) {
			t.Fatalf("at +%s: delay %s, retry +%s, want %s and +%s", c.at, p.delay, p.retry.Sub(now), c.delay, c.retry)
		}
		if got := logs.count(replicaPlacementLogPrefix); got != c.lines {
			t.Fatalf("at +%s: %d lines, want %d:\n%s", c.at, got, c.lines, logs.String())
		}
	}
	line, _, _ := strings.Cut(logs.String(), "\n")
	for _, want := range []string{rec.Host, "read route", cause.Error()} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q does not name %q", line, want)
		}
	}
}

// A record whose lifetime cannot be worked out is skipped on every tick, with
// no backoff to pace a log line: it says so once for each assignment.
func TestReplicaPlacementLogsIncarnationFailureOnce(t *testing.T) {
	logs := captureLogBuffer(t)
	ctx := context.Background()
	w, rec := replicaRetiringWorker(t, func(context.Context, replicas.Identity, uint64) error {
		t.Error("retired with no lifetime")
		return nil
	})
	rec.Account, rec.CreatedAt = "NOT VALID", time.Time{}
	w.observe(rec)
	now := time.Now()
	for i := range 5 {
		w.run(ctx, now.Add(time.Duration(i)*time.Minute))
	}
	if got := logs.count(replicaPlacementLogPrefix); got != 1 {
		t.Fatalf("%d lines for five skipped ticks, want 1:\n%s", got, logs.String())
	}
	for _, want := range []string{rec.Host, "incarnation", provision.ErrMalformedIncarnation.Error()} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log %q does not name %q", logs.String(), want)
		}
	}
	if p := w.pending[rec.Host]; p.delay != 0 || !p.retry.IsZero() {
		t.Fatalf("a skipped record gained a backoff: delay %s, retry %s", p.delay, p.retry)
	}
	next := *rec.ReplicaAssignment
	next.Revision++
	rec.ReplicaAssignment = &next
	w.observe(rec)
	w.run(ctx, now)
	if got := logs.count(replicaPlacementLogPrefix); got != 2 {
		t.Fatalf("%d lines after a new revision, want 2:\n%s", got, logs.String())
	}
}

// What is not a failure to retry is not logged as one.
func TestReplicaPlacementQuietWhenNothingFailed(t *testing.T) {
	t.Run("a fenced retirement is finished", func(t *testing.T) {
		logs := captureLogBuffer(t)
		w, rec := replicaRetiringWorker(t, func(context.Context, replicas.Identity, uint64) error { return replicas.ErrFenced })
		w.run(context.Background(), time.Now())
		if !w.pending[rec.Host].done || logs.count(replicaPlacementLogPrefix) != 0 {
			t.Fatalf("done %v, log:\n%s", w.pending[rec.Host].done, logs.String())
		}
	})
	t.Run("the worker stopping", func(t *testing.T) {
		logs := captureLogBuffer(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		w, _ := replicaRetiringWorker(t, func(ctx context.Context, _ replicas.Identity, _ uint64) error { return ctx.Err() })
		w.run(ctx, time.Now())
		if logs.count(replicaPlacementLogPrefix) != 0 {
			t.Fatalf("shutdown logged as a failure:\n%s", logs.String())
		}
	})
}

// placementPutRefusal refuses every write.
type placementPutRefusal struct {
	release.Store
	err error
}

func (s *placementPutRefusal) Put(context.Context, string, []byte, string) (string, error) {
	return "", s.err
}

// The coordinator's two steps name themselves.
func TestReplicaPlacementLogsCoordinatorSteps(t *testing.T) {
	now := time.Now()
	lease := replicas.Coordinator{Term: "term", Box: "a", BootID: "boot", ExpiresAt: now.Add(time.Hour)}
	for _, c := range []struct {
		name, step, cause string
		acquire           error
		put               error
	}{
		{name: "acquire", step: "acquire", cause: "no coordinator today", acquire: errors.New("no coordinator today")},
		{name: "publish", step: "publish", cause: "bucket refused", put: errors.New("bucket refused")},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLogBuffer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			reg := testRegistry(t)
			rec := provision.Record{Account: "bab", App: "shop", Host: "shop.example.com", Region: "fleet/pi", FleetBox: "a", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), RecordSeq: 1, Coordinator: &lease, ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}}
			client := activator.NewCoordinatorClient("a", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
				if c.acquire != nil {
					return replicas.CoordinatorReply{}, c.acquire
				}
				return replicas.CoordinatorReply{Lease: lease, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
			}, nil)
			defer client.Close(ctx)
			store := &placementPutRefusal{Store: release.NewDirStore(t.TempDir()), err: c.put}
			w := &replicaPlacementWorker{reg: reg, box: "a", coordinator: client, publisher: &statelessBindingPublisher{store: store, fleet: "pi", box: "a", coordinator: client}}
			if err := reg.Upsert(provision.RouteFor(rec, t.TempDir(), "", false, nil)); err != nil {
				t.Fatal(err)
			}
			w.observe(rec)
			w.run(ctx, now)
			w.run(ctx, now) // inside the wait
			if got := logs.count(replicaPlacementLogPrefix); got != 1 {
				t.Fatalf("%d lines, want 1:\n%s", got, logs.String())
			}
			for _, want := range []string{rec.Host, c.step, c.cause} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log %q does not name %q", logs.String(), want)
				}
			}
			if w.pending[rec.Host].done {
				t.Fatal("a failed step counted as done")
			}
		})
	}
}
