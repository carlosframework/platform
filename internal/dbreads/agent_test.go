package dbreads

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
)

// The identity check (spec §8.2): the record as the envelope named it, or a
// code. T9's stages are Task 11's; this is the check itself.
func TestCheckIsTheRecordAsTheEnvelopeNamedIt(t *testing.T) {
	t.Parallel()
	no := false
	for name, c := range map[string]struct {
		change func(fx *fixture)
		want   string
	}{
		"unchanged":               {func(*fixture) {}, ""},
		"moved to another region": {func(fx *fixture) { r := fx.record(); r.Region = "ie"; fx.putRecord(r) }, CodeRecordChanged},
		"moving": {func(fx *fixture) {
			r := fx.record()
			r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
			fx.putRecord(r)
		}, CodeMoving},
		"recreated in the account": {func(fx *fixture) { r := fx.record(); r.CreatedAt = r.CreatedAt.Add(time.Hour); fx.putRecord(r) }, CodeRecordChanged},
		"recreated in another account": {func(fx *fixture) {
			created := fx.record().CreatedAt
			fx.store.Delete(context.Background(), provision.RecordKey(fxAccount, fxApp, fxHost))
			fx.putRecordUnder("bac", provision.Record{Region: "uk", CreatedAt: created})
		}, CodeRecordChanged},
		"no longer sleeps":  {func(fx *fixture) { r := fx.record(); r.Hibernate = &no; fx.putRecord(r) }, CodeRecordChanged},
		"pooled":            {func(fx *fixture) { r := fx.record(); r.Pool = "shared"; fx.putRecord(r) }, CodeRecordChanged},
		"placed on a fleet": {func(fx *fixture) { r := fx.record(); r.Region = "fleet/acme"; fx.putRecord(r) }, CodeRecordChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t, 0)
			req := fx.request("SELECT 1", "")
			c.change(fx)
			a, _ := fx.agent("uk-1")
			_, code, err := a.check(context.Background(), req)
			if err != nil || code != c.want {
				t.Fatalf("check = %q, %v; want %q", code, err, c.want)
			}
		})
	}
}

// T5: two capable boxes in one region; exactly one owns each read, across
// 1,000 reads with random jitter.
func TestElectionOneOwnerAcrossTwoAgents(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 0)
	a, _ := fx.agent("uk-1")
	b, _ := fx.agent("uk-2")
	var mu sync.Mutex
	owners := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 1000; i++ {
		id, err := MintID()
		if err != nil {
			t.Fatal(err)
		}
		for _, ag := range []*Agent{a, b} {
			wg.Add(1)
			go func(ag *Agent) {
				defer wg.Done()
				time.Sleep(rand.N(2 * time.Millisecond))
				if _, ok := ag.elect(context.Background(), id); ok {
					mu.Lock()
					owners[id]++
					mu.Unlock()
				}
			}(ag)
		}
	}
	wg.Wait()
	if len(owners) != 1000 {
		t.Fatalf("%d reads have an owner, want 1000", len(owners))
	}
	for id, n := range owners {
		if n != 1 {
			t.Fatalf("%s has %d owners", id, n)
		}
	}
}

// lossyStore commits some Puts and then answers an error: a response lost
// on the way back (T5, codex 16).
type lossyStore struct {
	release.Store
	lose   func(key string) bool
	refuse func(key string) bool
}

func (s lossyStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if s.refuse != nil && s.refuse(key) {
		return "", errors.New("connection reset before the write")
	}
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err == nil && s.lose != nil && s.lose(key) {
		return "", errors.New("connection reset after the write")
	}
	return etag, err
}

// A box whose picked create commits but answers an error reads it back and
// owns the read.
func TestElectionReadsBackALostAnswer(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 0)
	a, _ := fx.agent("uk-1", func(c *AgentConfig, _ *inProcWorkers) {
		c.Store = lossyStore{Store: fx.store, lose: func(string) bool { return true }}
	})
	if _, ok := a.elect(context.Background(), "dbr_aaaaaaaaaaaaaaaaaaaaaaaaaa"); !ok {
		t.Fatal("a lost answer to a create that landed was not owned")
	}
}

// A box whose create answers an error while another box owns the read steps
// away; so does one whose read-back fails.
func TestElectionStepsAwayFromAnotherOwner(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 0)
	a, _ := fx.agent("uk-1")
	id := "dbr_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, ok := a.elect(context.Background(), id); !ok {
		t.Fatal("the first create did not own")
	}
	b, _ := fx.agent("uk-2", func(c *AgentConfig, _ *inProcWorkers) {
		c.Store = lossyStore{Store: fx.store, refuse: func(string) bool { return true }}
	})
	if _, ok := b.elect(context.Background(), id); ok {
		t.Fatal("a box owned a read another box had picked")
	}
	c, _ := fx.agent("uk-3", func(cfg *AgentConfig, _ *inProcWorkers) {
		cfg.Store = failingGets{lossyStore{Store: fx.store, refuse: func(string) bool { return true }}}
	})
	if _, ok := c.elect(context.Background(), "dbr_bbbbbbbbbbbbbbbbbbbbbbbbbb"); ok {
		t.Fatal("a box owned a read it could not read back")
	}
}

type failingGets struct{ release.Store }

func (failingGets) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("timeout")
}

// listingStore records the prefix of every List.
type listingStore struct {
	release.Store
	mu       sync.Mutex
	prefixes []string
}

func (s *listingStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.prefixes = append(s.prefixes, prefix)
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

func (s *listingStore) listed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prefixes...)
}

// Spec §3.5: last hour's queue can hold an in-window entry only while
// now-PickupWindow-Skew falls in the previous hour, the first two minutes
// of an hour; after that a pass lists this hour's queue alone.
func TestPassListsPreviousHourOnlyEarly(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 10, 22, 11, 0, 0, 0, time.UTC)
	this, last := QueueHourPrefix("uk", hour), QueueHourPrefix("uk", hour.Add(-time.Hour))
	for _, c := range []struct {
		at   time.Duration
		want []string
	}{
		{0, []string{last, this}},
		{90 * time.Second, []string{last, this}},
		{2*time.Minute - time.Millisecond, []string{last, this}},
		{2 * time.Minute, []string{this}},
		{5 * time.Minute, []string{this}},
		{59 * time.Minute, []string{this}},
	} {
		fx := newFixture(t, 0)
		ls := &listingStore{Store: fx.store}
		now := hour.Add(c.at)
		a, _ := fx.agent("uk-1", func(cfg *AgentConfig, _ *inProcWorkers) {
			cfg.Store = ls
			cfg.Now = func() time.Time { return now }
		})
		a.Pass(context.Background())
		got := ls.listed()
		if len(got) != len(c.want) {
			t.Errorf("at %s: listed %q, want %q", now.Format("15:04:05.000"), got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("at %s: listed %q, want %q", now.Format("15:04:05.000"), got, c.want)
				break
			}
		}
		if open := previousHourOpen(now); open != (len(c.want) == 2) {
			t.Errorf("at %s: previousHourOpen %v", now.Format("15:04:05.000"), open)
		}
	}
}

// An in-window entry under last hour's prefix is still served a minute into
// the hour, and one at InWindow's very edge is still considered.
func TestPreviousHourEntryStillServedAtMinuteOne(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 1)
	fx.now = time.Date(2026, 10, 22, 10, 59, 50, 0, time.UTC)
	a, _ := fx.agent("uk-1", func(c *AgentConfig, _ *inProcWorkers) {
		c.Now = func() time.Time { return time.Date(2026, 10, 22, 11, 0, 50, 0, time.UTC) }
	})
	req := fx.request("SELECT count(*) FROM t", "")
	fx.submit(req)
	a.Pass(context.Background())
	a.Wait()
	if _, _, r := fx.answer(req.ID); r.State != StateDone {
		t.Fatalf("%+v", r)
	}

	// The edge: issued 10:59:59, now 11:01:59, so InWindow holds and the
	// request is read (Verify's own, tighter age bound then refuses it).
	edge := newFixture(t, 0)
	cs := &countingStore{Store: edge.store}
	edge.now = time.Date(2026, 10, 22, 10, 59, 59, 0, time.UTC)
	now := time.Date(2026, 10, 22, 11, 1, 59, 0, time.UTC)
	e := edge.submit(edge.request("SELECT 1", ""))
	if !InWindow(e.Issued, now) {
		t.Fatal("the edge entry is out of window")
	}
	b, _ := edge.agent("uk-1", func(c *AgentConfig, _ *inProcWorkers) {
		c.Store = cs
		c.Now = func() time.Time { return now }
	})
	b.Pass(context.Background())
	b.Wait()
	if cs.requestGets.Load() != 1 {
		t.Fatalf("the edge entry's request was read %d times, want 1", cs.requestGets.Load())
	}
}

// The request witness for a pass (spec 2026-11-28 §3.5, §6): an idle
// agent's first pass and its repeated pass ListEvery later, on one agent
// over a counting DirStore, inside an hour's first two minutes (both
// queues) and outside them (this hour's alone). An empty queue costs its
// LISTs and nothing else.
func TestPassRequestWitness(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start time.Time
		lists int
	}{
		{"first two minutes", time.Date(2026, 10, 22, 11, 0, 20, 0, time.UTC), 2},
		{"rest of the hour", time.Date(2026, 10, 22, 11, 5, 0, 0, time.UTC), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t, 0)
			d := release.NewDirStore(t.TempDir())
			d.Requests = &release.RequestCounter{}
			wit := requestwitness.New(d.Requests)
			var mu sync.Mutex
			now := c.start
			a, w := fx.agent("uk-1", func(cfg *AgentConfig, _ *inProcWorkers) {
				cfg.Store = d
				cfg.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			})
			want := map[string]int{"ListObjectsV2 other": c.lists}

			wit.Reset()
			a.Pass(context.Background())
			a.Wait()
			requestwitness.Require(t, "a cold idle pass", wit.Counts(), want)

			mu.Lock()
			now = now.Add(ListEvery)
			mu.Unlock()
			wit.Reset()
			a.Pass(context.Background())
			a.Wait()
			requestwitness.Require(t, "a warm idle pass", wit.Counts(), want)
			if w.dials.Load() != 0 {
				t.Fatalf("an idle pass dialed %d workers", w.dials.Load())
			}
		})
	}
}
