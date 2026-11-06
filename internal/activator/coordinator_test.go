package activator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

func TestCoordinatorTermFencesLateResults(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	var lease *replicas.Coordinator
	exchange := func(_ context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		next, err := replicas.ChangeCoordinator(lease, c, now)
		if err != nil {
			return replicas.CoordinatorReply{}, err
		}
		lease = &next
		return replicas.CoordinatorReply{Lease: next, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}
	id := replicas.Identity{Account: "a", App: "shop", Host: "shop.example.com", Incarnation: "life"}
	releaseState := func(_ context.Context, _ replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
		err := replicas.CheckAuthority(lease, change.Term, "box", "boot", now)
		return replicas.Deploy{}, err
	}
	a := NewCoordinatorClient("box", "boot", exchange, releaseState)
	a.now = func() time.Time { return now }
	old, err := a.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	oldTerm := lease.Term
	now = now.Add(replicas.CoordinatorTTL + time.Second)
	b := NewCoordinatorClient("box", "boot", exchange, releaseState)
	b.now = a.now
	fresh, err := b.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	newTerm := lease.Term
	_, lateSuccessErr := a.ReleaseState(ctx, id, replicas.ReleaseChange{Op: "released", ID: "deploy", Term: oldTerm})
	if old.Err() == nil {
		t.Fatal("old authority remained live")
	}
	_, lateRenewErr := exchange(ctx, id, replicas.CoordinatorChange{Op: "renew", Term: oldTerm, Box: "box", BootID: "boot"})
	webStops, workerStops := replicaTermExecution(t)
	if oldTerm == newTerm || lateSuccessErr == nil || lateRenewErr == nil {
		t.Fatal("expired term remained authoritative")
	}
	if webStops != 0 || workerStops != 0 {
		t.Fatal("coordination stopped serving")
	}
	if err := fresh.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinatorRejectsLateReply(t *testing.T) {
	now := time.Now()
	c := NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, _ replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		now = now.Add(replicas.CoordinatorTTL)
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	c.now = func() time.Time { return now }
	if _, err := c.Acquire(context.Background(), replicas.Identity{}); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("late reply: %v", err)
	}
}

func TestCoordinatorFollowerBackoffAndShutdown(t *testing.T) {
	now := time.Now()
	calls := 0
	c := NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, _ replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		calls++
		return replicas.CoordinatorReply{}, &replicas.CoordinatorHeldError{RetryAt: now.Add(time.Minute)}
	}, nil)
	c.now = func() time.Time { return now }
	id := replicas.Identity{Host: "shop.example.com"}
	for i := 0; i < 3; i++ {
		_, _ = c.Acquire(context.Background(), id)
	}
	if calls != 1 {
		t.Fatalf("follower requests = %d", calls)
	}
	c.Close(context.Background())
	now = now.Add(time.Hour)
	if _, err := c.Acquire(context.Background(), id); err == nil {
		t.Fatal("closed client acquired")
	}
}

func TestCoordinatorRenewsOnlyHeldTerm(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	renews, releases := 0, 0
	var client *CoordinationClient
	client = NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		if c.Op == "renew" {
			renews++
			if c.Term != "term" {
				t.Fatal("renewal changed term")
			}
			if err := client.held[replicas.Identity{}].Err(); err != nil {
				t.Fatal(err)
			}
		}
		if c.Op == "release" {
			releases++
		}
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	client.now = func() time.Time { return now }
	a, err := client.Acquire(ctx, replicas.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := a.SafeUntil()
	client.Tick(ctx)
	if renews != 0 {
		t.Fatal("early renewal")
	}
	now = now.Add(replicas.CoordinatorRenewAfter)
	client.Tick(ctx)
	after, err := a.SafeUntil()
	if err != nil || !after.After(before) || renews != 1 {
		t.Fatalf("renewal: %v %v, calls %d", after, err, renews)
	}
	client.Close(ctx)
	select {
	case <-a.Lost():
	default:
		t.Fatal("shutdown did not close authority")
	}
	if a.Err() == nil || releases != 1 {
		t.Fatal("shutdown did not release")
	}
	client.Tick(ctx)
	if renews != 1 {
		t.Fatal("renewed after shutdown")
	}
}

func TestCoordinatorRenewalCannotBridgeExpiredSafety(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	c := NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, change replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		if change.Op == "renew" {
			now = now.Add(replicas.CoordinatorTTL)
		}
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	c.now = func() time.Time { return now }
	a, err := c.Acquire(ctx, replicas.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(replicas.CoordinatorRenewAfter)
	c.Tick(ctx)
	if a.Err() == nil {
		t.Fatal("renewal bridged an expired safety deadline")
	}
}

func TestReplicaReleaseLostSuccessReplyClient(t *testing.T) {
	ctx := context.Background()
	calls := 0
	id := replicas.Identity{Incarnation: "life"}
	target := replicas.Build{Version: "v1", Digest: "digest"}
	var durable replicas.Deploy
	c := NewCoordinatorClient("box", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, func(_ context.Context, _ replicas.Identity, ch replicas.ReleaseChange) (replicas.Deploy, error) {
		calls++
		if calls == 1 {
			durable = replicas.Deploy{ID: ch.ID, Incarnation: id.Incarnation, Term: ch.Term, Target: ch.Target, Phase: "released", Revision: 3}
			return replicas.Deploy{}, errors.New("reply lost")
		}
		return durable, nil
	})
	if _, err := c.Acquire(ctx, id); err != nil {
		t.Fatal(err)
	}
	ch := replicas.ReleaseChange{ID: "deploy", Op: "released", Term: "term", Revision: 2, Target: target}
	if _, err := c.ReleaseState(ctx, id, ch); err == nil {
		t.Fatal("transport failure missing")
	}
	got, err := c.ReleaseState(ctx, id, ch)
	if err != nil || got.Phase != "released" || calls != 2 {
		t.Fatalf("recovery: %+v %v, calls %d", got, err, calls)
	}
}

func TestCoordinatorSafetyDeadlineUsesRequestStart(t *testing.T) {
	start := time.Now()
	now := start
	c := NewCoordinatorClient("box", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		now = now.Add(20 * time.Second)
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	c.now = func() time.Time { return now }
	a, err := c.Acquire(context.Background(), replicas.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	until, err := a.SafeUntil()
	if err != nil {
		t.Fatal(err)
	}
	if !until.Equal(start.Add(replicas.CoordinatorTTL - replicas.CoordinatorSafetyMargin)) {
		t.Fatalf("deadline includes response latency: %v", until)
	}
	now = until
	c.Tick(context.Background())
	select {
	case <-a.Lost():
	default:
		t.Fatal("expiry did not close authority")
	}
}

func TestCoordinatorReleaseStateRejectsLateResults(t *testing.T) {
	now := time.Now()
	id := replicas.Identity{Incarnation: "life"}
	c := NewCoordinatorClient("box", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, func(_ context.Context, _ replicas.Identity, ch replicas.ReleaseChange) (replicas.Deploy, error) {
		now = now.Add(replicas.CoordinatorTTL)
		return replicas.Deploy{ID: ch.ID, Term: ch.Term, Target: ch.Target, Phase: ch.Op, Incarnation: id.Incarnation}, nil
	})
	c.now = func() time.Time { return now }
	if _, err := c.Acquire(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReleaseState(context.Background(), id, replicas.ReleaseChange{Op: "released", ID: "deploy", Term: "term"}); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("late success: %v", err)
	}
}

func TestCoordinatorReleaseStateFillsOnlyOmittedTerm(t *testing.T) {
	c := NewCoordinatorClient("box", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "current", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, func(_ context.Context, id replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
		if change.Term != "current" {
			t.Fatal("omitted term was not filled")
		}
		return replicas.Deploy{ID: change.ID, Term: change.Term, Phase: "pending", Target: change.Target, Incarnation: id.Incarnation}, nil
	})
	ctx := context.Background()
	id := replicas.Identity{Incarnation: "life"}
	if _, err := c.Acquire(ctx, id); err != nil {
		t.Fatal(err)
	}
	change := replicas.ReleaseChange{Op: "begin", ID: "deploy", Target: replicas.Build{Version: "v2", Digest: "canonical"}}
	if _, err := c.ReleaseState(ctx, id, change); err != nil {
		t.Fatal(err)
	}
	change.Term = "stale"
	if _, err := c.ReleaseState(ctx, id, change); err == nil {
		t.Fatal("explicit stale term was replaced")
	}
}

func TestCoordinatorRenewalTransientAndRefusal(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, replicas.ErrFenced, &replicas.CoordinatorHeldError{}} {
		t.Run(failure.Error(), func(t *testing.T) {
			now := time.Now()
			var renewErr error
			calls := 0
			c := NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, change replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
				if change.Op == "renew" {
					calls++
					if renewErr != nil {
						return replicas.CoordinatorReply{}, renewErr
					}
				}
				return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
			}, nil)
			c.now = func() time.Time { return now }
			a, err := c.Acquire(context.Background(), replicas.Identity{})
			if err != nil {
				t.Fatal(err)
			}
			until, _ := a.SafeUntil()
			renewErr = failure
			now = now.Add(replicas.CoordinatorRenewAfter)
			c.Tick(context.Background())
			if failure != context.DeadlineExceeded {
				if a.Err() == nil {
					t.Fatal("refusal retained authority")
				}
				return
			}
			if a.Err() != nil {
				t.Fatal("transient error lost authority")
			}
			if got, _ := a.SafeUntil(); got != until {
				t.Fatal("error extended deadline")
			}
			renewErr = nil
			now = now.Add(time.Second)
			c.Tick(context.Background())
			extended, err := a.SafeUntil()
			if err != nil || !extended.After(until) || calls != 2 {
				t.Fatal("renewal did not recover")
			}
			renewErr = failure
			now = extended
			c.Tick(context.Background())
			if a.Err() == nil {
				t.Fatal("deadline retained authority")
			}
		})
	}
}

func TestCoordinatorHeldAuthorityLookup(t *testing.T) {
	now := time.Now()
	calls := 0
	c := NewCoordinatorClient("box", "boot", func(_ context.Context, _ replicas.Identity, _ replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		calls++
		return replicas.CoordinatorReply{Lease: replicas.Coordinator{Term: "term", Box: "box", BootID: "boot"}, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	c.now = func() time.Time { return now }
	b := &ExecBackend{ServedPools: eligibleSharedPools, Coordination: c}
	id := replicas.Identity{Account: "a", App: "shop", Host: "shop.example.com", Incarnation: "one"}
	if c.Held(id) != nil || b.coordinationAuthority(id.Host) != nil || calls != 0 {
		t.Fatal("lookup acquired authority")
	}
	held, err := c.Acquire(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Held(id) != held || b.coordinationAuthority(id.Host) != held {
		t.Fatal("held authority not handed off")
	}
	other := id
	other.Incarnation = "two"
	if c.Held(other) != nil {
		t.Fatal("lookup crossed lifetime")
	}
	if _, err := c.Acquire(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if b.coordinationAuthority(id.Host) != nil {
		t.Fatal("ambiguous host granted authority")
	}
	now = now.Add(replicas.CoordinatorTTL)
	if c.Held(id) != nil || b.coordinationAuthority(id.Host) != nil {
		t.Fatal("expired authority handed off")
	}
	select {
	case <-held.Lost():
	default:
		t.Fatal("expired authority not lost")
	}
	if calls != 2 {
		t.Fatal("lookup made a network request")
	}
	c.Close(context.Background())
	if c.Held(id) != nil || b.coordinationAuthority(id.Host) != nil {
		t.Fatal("closed client handed off authority")
	}
	if (&ExecBackend{ServedPools: eligibleSharedPools}).coordinationAuthority(id.Host) != nil {
		t.Fatal("unwired backend granted authority")
	}
}
