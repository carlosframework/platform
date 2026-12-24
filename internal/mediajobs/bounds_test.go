package mediajobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// stall is every collaborator at once: each call waits until its context
// ends and answers the context's error. It records the deadline it saw,
// and then, when entered is set, says so on it.
type stall struct {
	deadlines map[string]time.Duration
	entered   chan struct{}
}

func (s *stall) wait(ctx context.Context, name string) error {
	dl, ok := ctx.Deadline()
	if !ok {
		s.deadlines[name] = -1
	} else {
		s.deadlines[name] = time.Until(dl)
	}
	if s.entered != nil {
		s.entered <- struct{}{}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *stall) Run(ctx context.Context, _ media.RunRequest) (string, error) {
	return "", s.wait(ctx, "Run")
}
func (s *stall) Describe(ctx context.Context, _ []string) ([]media.Task, []string, error) {
	return nil, nil, s.wait(ctx, "Describe")
}
func (s *stall) ListByStartedBy(ctx context.Context, _ string) (media.Task, bool, error) {
	return media.Task{}, false, s.wait(ctx, "ListByStartedBy")
}
func (s *stall) Stop(ctx context.Context, _, _ string) error { return s.wait(ctx, "Stop") }
func (s *stall) CheckRevision(ctx context.Context, _ media.ClassKey) error {
	return s.wait(ctx, "CheckRevision")
}
func (s *stall) Head(ctx context.Context, _, _ string) (media.ObjectHead, error) {
	return media.ObjectHead{}, s.wait(ctx, "Head")
}
func (s *stall) Grant(ctx context.Context, _ media.GrantRequest) (media.Transfers, time.Time, error) {
	return media.Transfers{}, time.Time{}, s.wait(ctx, "Grant")
}
func (s *stall) ReadResult(ctx context.Context, _ string) ([]byte, error) {
	return nil, s.wait(ctx, "ReadResult")
}
func (s *stall) ReadProgress(ctx context.Context, _ string) ([]byte, error) {
	return nil, s.wait(ctx, "ReadProgress")
}
func (s *stall) DeleteResult(ctx context.Context, _ string) error { return s.wait(ctx, "DeleteResult") }
func (s *stall) DeleteOutputs(ctx context.Context, _ string, _ []string) error {
	return s.wait(ctx, "DeleteOutputs")
}
func (s *stall) Lock(string, string) func() { return func() {} }
func (s *stall) Current(ctx context.Context, _, _ string) (StoreFacts, error) {
	return StoreFacts{}, s.wait(ctx, "Current")
}

// TestEveryCallIsBounded: each engine, grants and store call the job table
// makes gets its own deadline, and a stalled call returns the context's
// error once it passes, with the caller's context still live. The default
// bounds are the named constants.
func TestEveryCallIsBounded(t *testing.T) {
	want := map[string]time.Duration{
		"Run": EngineCallTimeout, "Describe": EngineCallTimeout, "Stop": EngineCallTimeout, "CheckRevision": EngineCallTimeout,
		"ListByStartedBy": EngineListTimeout,
		"Head":            GrantsCallTimeout, "Grant": GrantsCallTimeout, "ReadResult": GrantsCallTimeout, "ReadProgress": GrantsCallTimeout,
		"DeleteResult": GrantsCallTimeout, "DeleteOutputs": GrantsCallTimeout,
		"Current": StoreCheckTimeout,
	}
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		check   func(t *testing.T, call string, saw time.Duration)
	}{
		{"defaults", 0, func(t *testing.T, call string, saw time.Duration) {
			if saw <= want[call]-time.Second || saw > want[call] {
				t.Errorf("%s saw a deadline %s away, want %s", call, saw, want[call])
			}
		}},
		{"override", 20 * time.Millisecond, func(t *testing.T, call string, saw time.Duration) {
			if saw < 0 || saw > 20*time.Millisecond {
				t.Errorf("%s saw a deadline %s away, want 20ms", call, saw)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stall{deadlines: map[string]time.Duration{}}
			d := bound(Deps{Engine: s, Grants: s, Stores: s, CallTimeout: tc.timeout})
			// The closures read ctx when called, so the defaults case can
			// give each call its own caller context.
			ctx := context.Background()
			calls := map[string]func() error{
				"Run":             func() error { _, err := d.Engine.Run(ctx, media.RunRequest{}); return err },
				"Describe":        func() error { _, _, err := d.Engine.Describe(ctx, nil); return err },
				"ListByStartedBy": func() error { _, _, err := d.Engine.ListByStartedBy(ctx, "x"); return err },
				"Stop":            func() error { return d.Engine.Stop(ctx, "a", "r") },
				"CheckRevision":   func() error { return d.Engine.CheckRevision(ctx, media.ClassKey{}) },
				"Head":            func() error { _, err := d.Grants.Head(ctx, "b", "k"); return err },
				"Grant":           func() error { _, _, err := d.Grants.Grant(ctx, media.GrantRequest{}); return err },
				"ReadResult":      func() error { _, err := d.Grants.ReadResult(ctx, "x"); return err },
				"ReadProgress":    func() error { _, err := d.Grants.ReadProgress(ctx, "x"); return err },
				"DeleteResult":    func() error { return d.Grants.DeleteResult(ctx, "x") },
				"DeleteOutputs":   func() error { return d.Grants.DeleteOutputs(ctx, "b", nil) },
				"Current":         func() error { _, err := d.Stores.Current(ctx, "a", "p"); return err },
			}
			if len(calls) != len(want) {
				t.Fatalf("%d calls for %d bounds", len(calls), len(want))
			}
			if tc.timeout == 0 {
				// The defaults are too long to wait out: each call runs under
				// a caller context cancelled once the stalled call says it
				// has recorded its deadline.
				s.entered = make(chan struct{})
				for name, call := range calls {
					c, cancel := context.WithCancel(context.Background())
					ctx = c
					go func() { <-s.entered; cancel() }()
					if err := call(); !errors.Is(err, context.Canceled) {
						t.Errorf("%s answered %v, want the caller's cancellation", name, err)
					}
					tc.check(t, name, s.deadlines[name])
				}
				return
			}
			for name, call := range calls {
				if err := call(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s answered %v, want its own deadline exceeded", name, err)
				}
				tc.check(t, name, s.deadlines[name])
				if ctx.Err() != nil {
					t.Fatal("a call's deadline ended the caller's context")
				}
			}
		})
	}
}

// TestBoundLeavesNilCollaboratorsNil: an unconfigured engine, grants or
// store guard stays nil, which the job table reads as not configured.
func TestBoundLeavesNilCollaboratorsNil(t *testing.T) {
	d := bound(Deps{})
	if d.Engine != nil || d.Grants != nil || d.Stores != nil {
		t.Fatalf("bound(Deps{}) = %+v, want nil collaborators", d)
	}
}
